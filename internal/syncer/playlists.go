package syncer

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/michaelyang12/spindle/internal/contract"
	"github.com/michaelyang12/spindle/internal/spotify"
	"github.com/michaelyang12/spindle/internal/store"
)

// syncPlaylists stores the user's own playlists. A playlist's items are
// re-read only when its snapshot_id changed (or with Full), and replace the
// stored ones: only current contents are kept. A playlist that cannot be
// read is reported and skipped; the rest still sync.
func (s *Syncer) syncPlaylists(ctx context.Context, st *step) error {
	me, err := s.me(ctx)
	if err != nil {
		return err
	}
	var owned []spotify.Playlist
	firstTotal, lastTotal, listed := -1, 0, 0
	for offset := 0; ; {
		page, err := s.API.MyPlaylists(ctx, offset)
		if err != nil {
			return err
		}
		if firstTotal < 0 {
			firstTotal = page.Total
		}
		lastTotal = page.Total
		listed += len(page.Items)
		for _, p := range page.Items {
			if p.ID != "" && p.Owner.ID == me.ID {
				owned = append(owned, p)
			}
		}
		if page.Next == "" || len(page.Items) == 0 {
			break
		}
		offset += len(page.Items)
	}

	if err := store.SetState(ctx, s.DB, store.PlaylistListReadKey, time.Now().UTC().Format(store.MilliTime)); err != nil {
		return err
	}
	st.counts["playlists"] = len(owned)
	st.counts["playlists_updated"], st.counts["playlist_errors"] = 0, 0
	keep := make([]string, 0, len(owned))
	for i := range owned {
		p := &owned[i]
		keep = append(keep, p.ID)
		if err := store.UpsertPlaylist(ctx, s.DB, p); err != nil {
			return err
		}
		stored, err := s.DB.StoredSnapshot(ctx, p.ID)
		if err != nil {
			return err
		}
		if !s.Full && stored != "" && stored == p.SnapshotID {
			continue
		}
		snapshot, items, err := FetchSnapshot(ctx, s.API, p.ID, p.SnapshotID)
		if skippable(err) || errors.Is(err, ErrUnstable) {
			st.counts["playlist_errors"]++
			st.warn("playlist %s (%s): %v", p.Name, p.ID, err)
			continue
		}
		if err != nil {
			return err
		}
		err = s.DB.Tx(ctx, func(tx *sql.Tx) error {
			return store.SaveItems(ctx, tx, p.ID, snapshot, items)
		})
		if err != nil {
			return err
		}
		st.counts["playlists_updated"]++
	}
	if firstTotal != lastTotal || listed != lastTotal {
		st.warnCode(contract.ChangedDuringRead, nil, "playlist list changed while syncing; removed playlists will be checked next run")
		return nil
	}
	removed, err := store.MarkPlaylistsRemoved(ctx, s.DB, keep)
	if err != nil {
		return err
	}
	st.counts["playlists_removed"] = removed
	return nil
}

// FetchSnapshot reads every entry of a playlist and returns them with the
// snapshot they belong to. expected is the snapshot the caller last saw
// ("" if unknown). Paging is not atomic, so after reading it re-checks the
// playlist's snapshot_id and reads again if the playlist changed meanwhile.
func FetchSnapshot(ctx context.Context, api *spotify.Client, id, expected string) (string, []spotify.PlaylistItem, error) {
	if expected == "" {
		pl, err := api.Playlist(ctx, id)
		if err != nil {
			return "", nil, err
		}
		expected = pl.SnapshotID
	}
	for attempt := 0; attempt < 3; attempt++ {
		items, err := fetchItems(ctx, api, id)
		if err != nil {
			return "", nil, err
		}
		pl, err := api.Playlist(ctx, id)
		if err != nil {
			return "", nil, err
		}
		if pl.SnapshotID == expected {
			return expected, items, nil
		}
		expected = pl.SnapshotID
	}
	return "", nil, fmt.Errorf("playlist %s: %w", id, ErrUnstable)
}

// ErrUnstable means a playlist changed on every attempt to read it.
var ErrUnstable = errors.New("playlist kept changing while it was read; try again later")

func fetchItems(ctx context.Context, api *spotify.Client, id string) ([]spotify.PlaylistItem, error) {
	var items []spotify.PlaylistItem
	for offset := 0; ; {
		page, err := api.PlaylistItems(ctx, id, offset)
		if err != nil {
			return nil, err
		}
		items = append(items, page.Items...)
		if page.Next == "" || len(page.Items) == 0 {
			return items, nil
		}
		offset += len(page.Items)
	}
}

// RefreshPlaylist brings one playlist's stored copy up to date: its
// metadata always, its items when the snapshot changed. It returns the
// metadata, with the snapshot the stored items belong to.
func RefreshPlaylist(ctx context.Context, db *store.DB, api *spotify.Client, id string) (*spotify.Playlist, error) {
	meta, err := api.Playlist(ctx, id)
	if err != nil {
		return nil, err
	}
	return refreshWith(ctx, db, api, meta)
}

// RefreshPlaylists does RefreshPlaylist for several playlists, reading
// their metadata in as few requests as it can (PlaylistMetas); items are
// read only for playlists whose snapshot changed.
func RefreshPlaylists(ctx context.Context, db *store.DB, api *spotify.Client, ids []string) (map[string]*spotify.Playlist, error) {
	metas, err := PlaylistMetas(ctx, db, api, ids)
	if err != nil {
		return nil, err
	}
	out := make(map[string]*spotify.Playlist, len(metas))
	for _, id := range ids {
		if out[id], err = refreshWith(ctx, db, api, metas[id]); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// PlaylistMetas reads the metadata (snapshot, name, description,
// visibility) of the given playlists. When there are more of them than
// pages in the user's playlist list, it reads the list (50 playlists a
// request) and then, one by one, only those it does not hold, such as
// playlists removed from the library; otherwise it reads each.
func PlaylistMetas(ctx context.Context, db *store.DB, api *spotify.Client, ids []string) (map[string]*spotify.Playlist, error) {
	out := map[string]*spotify.Playlist{}
	want := map[string]bool{}
	for _, id := range ids {
		want[id] = true
	}
	pages, err := db.ListedPlaylistPages(ctx, spotify.LibraryPageSize)
	if err != nil {
		return nil, err
	}
	if len(want) > pages {
		for offset := 0; ; {
			page, err := api.MyPlaylists(ctx, offset)
			if err != nil {
				return nil, err
			}
			for i := range page.Items {
				if p := page.Items[i]; want[p.ID] {
					out[p.ID] = &p
				}
			}
			if page.Next == "" || len(page.Items) == 0 || len(out) == len(want) {
				break
			}
			offset += len(page.Items)
		}
	}
	for _, id := range ids {
		if out[id] != nil {
			continue
		}
		meta, err := api.Playlist(ctx, id)
		if err != nil {
			return nil, err
		}
		out[id] = meta
	}
	return out, nil
}

func refreshWith(ctx context.Context, db *store.DB, api *spotify.Client, meta *spotify.Playlist) (*spotify.Playlist, error) {
	id := meta.ID
	stored, err := db.StoredSnapshot(ctx, id)
	if err != nil {
		return nil, err
	}
	var snapshot string
	var items []spotify.PlaylistItem
	if stored != meta.SnapshotID {
		if snapshot, items, err = FetchSnapshot(ctx, api, id, meta.SnapshotID); err != nil {
			return nil, err
		}
	}
	err = db.Tx(ctx, func(tx *sql.Tx) error {
		if err := store.RefreshPlaylistMeta(ctx, tx, meta); err != nil {
			return err
		}
		if snapshot == "" {
			return nil
		}
		return store.SaveItems(ctx, tx, id, snapshot, items)
	})
	if snapshot != "" {
		meta.SnapshotID = snapshot
	}
	return meta, err
}
