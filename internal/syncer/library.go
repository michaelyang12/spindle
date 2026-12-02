package syncer

import (
	"context"
	"database/sql"

	"github.com/michaelyang12/spindle/internal/spotify"
	"github.com/michaelyang12/spindle/internal/store"
)

type savedEntry struct {
	id      string
	addedAt string
	write   func(ctx context.Context, tx *sql.Tx) error
}

type savedPage struct {
	entries []savedEntry
	total   int
	more    bool
}

type savedSource struct {
	name  string
	kind  store.SavedKind
	fetch func(ctx context.Context, offset int) (savedPage, error)
}

func (s *Syncer) syncSavedTracks(ctx context.Context, counts map[string]int) error {
	return s.syncSaved(ctx, counts, savedSource{
		name: "tracks",
		kind: store.SavedTracksKind,
		fetch: func(ctx context.Context, offset int) (savedPage, error) {
			p, err := s.API.SavedTracks(ctx, offset)
			if err != nil {
				return savedPage{}, err
			}
			out := savedPage{total: p.Total, more: p.Next != ""}
			for i := range p.Items {
				it := &p.Items[i]
				if !it.Track.IsCatalogTrack() {
					continue
				}
				out.entries = append(out.entries, savedEntry{
					id:      it.Track.ID,
					addedAt: it.AddedAt,
					write:   func(ctx context.Context, tx *sql.Tx) error { return store.UpsertTrack(ctx, tx, &it.Track) },
				})
			}
			return out, nil
		},
	})
}

func (s *Syncer) syncSavedAlbums(ctx context.Context, counts map[string]int) error {
	return s.syncSaved(ctx, counts, savedSource{
		name: "albums",
		kind: store.SavedAlbumsKind,
		fetch: func(ctx context.Context, offset int) (savedPage, error) {
			p, err := s.API.SavedAlbums(ctx, offset)
			if err != nil {
				return savedPage{}, err
			}
			out := savedPage{total: p.Total, more: p.Next != ""}
			for i := range p.Items {
				it := &p.Items[i]
				if it.Album.ID == "" {
					continue
				}
				out.entries = append(out.entries, savedEntry{
					id:      it.Album.ID,
					addedAt: it.AddedAt,
					write:   func(ctx context.Context, tx *sql.Tx) error { return store.UpsertAlbum(ctx, tx, &it.Album) },
				})
			}
			return out, nil
		},
	})
}

// syncSaved mirrors a saved-items list. Spotify returns it newest first, so
// an incremental pass reads pages until it meets an item already stored with
// the same added_at. Removals cannot be seen that way, so if the local count
// then differs from Spotify's total it falls back to a full pass, which
// deletes whatever Spotify no longer lists.
func (s *Syncer) syncSaved(ctx context.Context, counts map[string]int, src savedSource) error {
	local, err := s.DB.CountSaved(ctx, src.kind)
	if err != nil {
		return err
	}
	if !s.Full && local > 0 {
		total, err := s.savedPass(ctx, counts, src, true, nil)
		if err != nil {
			return err
		}
		if local, err = s.DB.CountSaved(ctx, src.kind); err != nil {
			return err
		}
		if local == total {
			counts[src.name] = local
			return nil
		}
	}
	seen := map[string]bool{}
	if _, err := s.savedPass(ctx, counts, src, false, seen); err != nil {
		return err
	}
	ids, err := s.DB.SavedIDs(ctx, src.kind)
	if err != nil {
		return err
	}
	var gone []string
	for _, id := range ids {
		if !seen[id] {
			gone = append(gone, id)
		}
	}
	if len(gone) > 0 {
		if err := s.DB.Tx(ctx, func(tx *sql.Tx) error { return store.DeleteSaved(ctx, tx, src.kind, gone) }); err != nil {
			return err
		}
	}
	counts[src.name+"_removed"] += len(gone)
	counts[src.name] = len(ids) - len(gone)
	return nil
}

// savedPass reads pages from the newest item, storing each page in one
// transaction. With stopAtKnown it ends at the first already-stored item.
// It returns Spotify's reported total.
func (s *Syncer) savedPass(ctx context.Context, counts map[string]int, src savedSource, stopAtKnown bool, seen map[string]bool) (int, error) {
	offset := 0
	for {
		page, err := src.fetch(ctx, offset)
		if err != nil {
			return 0, err
		}
		var fresh []savedEntry
		stop := false
		for _, e := range page.entries {
			known, err := s.DB.HasSaved(ctx, src.kind, e.id, e.addedAt)
			if err != nil {
				return 0, err
			}
			if known && stopAtKnown {
				stop = true
				break
			}
			if seen != nil {
				seen[e.id] = true
			}
			if !known {
				fresh = append(fresh, e)
			}
		}
		if len(fresh) > 0 {
			err := s.DB.Tx(ctx, func(tx *sql.Tx) error {
				for _, e := range fresh {
					if err := e.write(ctx, tx); err != nil {
						return err
					}
					if err := store.SetSaved(ctx, tx, src.kind, e.id, e.addedAt); err != nil {
						return err
					}
				}
				return nil
			})
			if err != nil {
				return 0, err
			}
		}
		counts[src.name+"_added"] += len(fresh)
		if stop || !page.more || len(page.entries) == 0 {
			return page.total, nil
		}
		offset += len(page.entries)
	}
}

func (s *Syncer) syncFollowed(ctx context.Context, counts map[string]int) error {
	seen := map[string]bool{}
	after := ""
	for {
		page, err := s.API.FollowedArtists(ctx, after)
		if err != nil {
			return err
		}
		err = s.DB.Tx(ctx, func(tx *sql.Tx) error {
			for i := range page.Items {
				a := &page.Items[i]
				if a.ID == "" {
					continue
				}
				seen[a.ID] = true
				if err := store.UpsertArtist(ctx, tx, a); err != nil {
					return err
				}
				if err := store.SetFollowed(ctx, tx, a.ID); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
		if page.Next == "" || page.Cursors.After == "" || len(page.Items) == 0 {
			break
		}
		after = page.Cursors.After
	}
	ids, err := s.DB.FollowedIDs(ctx)
	if err != nil {
		return err
	}
	var gone []string
	for _, id := range ids {
		if !seen[id] {
			gone = append(gone, id)
		}
	}
	if len(gone) > 0 {
		if err := s.DB.Tx(ctx, func(tx *sql.Tx) error { return store.DeleteFollowed(ctx, tx, gone) }); err != nil {
			return err
		}
	}
	counts["followed"] = len(seen)
	counts["followed_removed"] = len(gone)
	return nil
}

func (s *Syncer) me(ctx context.Context) (*spotify.User, error) {
	u, err := s.API.Me(ctx)
	if err != nil {
		return nil, err
	}
	err = s.DB.Tx(ctx, func(tx *sql.Tx) error {
		if err := store.SetState(ctx, tx, "me.id", u.ID); err != nil {
			return err
		}
		return store.SetState(ctx, tx, "me.display_name", u.DisplayName)
	})
	return u, err
}
