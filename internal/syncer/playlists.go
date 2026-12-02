package syncer

import (
	"context"
	"database/sql"

	"github.com/michaelyang12/spindle/internal/spotify"
	"github.com/michaelyang12/spindle/internal/store"
)

// syncPlaylists stores the user's own playlists. A playlist's items are
// re-read only when its snapshot_id changed (or with Full), and each new
// snapshot is kept alongside the old ones.
func (s *Syncer) syncPlaylists(ctx context.Context, counts map[string]int) error {
	me, err := s.me(ctx)
	if err != nil {
		return err
	}
	var owned []spotify.Playlist
	for offset := 0; ; {
		page, err := s.API.MyPlaylists(ctx, offset)
		if err != nil {
			return err
		}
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
		items, err := FetchPlaylistItems(ctx, s.API, p.ID)
		if err != nil {
			return err
		}
		err = s.DB.Tx(ctx, func(tx *sql.Tx) error {
			return store.SaveSnapshot(ctx, tx, p.ID, p.SnapshotID, "sync", items)
		})
		if err != nil {
			return err
		}
		counts["playlists_updated"]++
	}
	removed, err := store.MarkPlaylistsRemoved(ctx, s.DB, keep)
	if err != nil {
		return err
	}
	counts["playlists"] = len(owned)
	counts["playlists_removed"] = removed
	return nil
}

// FetchPlaylistItems reads every entry of a playlist, in order.
func FetchPlaylistItems(ctx context.Context, api *spotify.Client, id string) ([]spotify.PlaylistItem, error) {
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
