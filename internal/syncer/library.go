package syncer

import (
	"context"
	"database/sql"
	"maps"
	"strconv"

	"github.com/michaelyang12/spindle/internal/contract"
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
	raw     int // items on the page, including skipped ones
	total   int
	more    bool
}

type savedSource struct {
	name  string
	kind  store.SavedKind
	fetch func(ctx context.Context, offset int) (savedPage, error)
}

func (s *Syncer) syncSavedTracks(ctx context.Context, st *step) error {
	return s.syncSaved(ctx, st, savedSource{
		name: "tracks",
		kind: store.SavedTracksKind,
		fetch: func(ctx context.Context, offset int) (savedPage, error) {
			p, err := s.API.SavedTracks(ctx, offset)
			if err != nil {
				return savedPage{}, err
			}
			out := savedPage{raw: len(p.Items), total: p.Total, more: p.Next != ""}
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

func (s *Syncer) syncSavedAlbums(ctx context.Context, st *step) error {
	return s.syncSaved(ctx, st, savedSource{
		name: "albums",
		kind: store.SavedAlbumsKind,
		fetch: func(ctx context.Context, offset int) (savedPage, error) {
			p, err := s.API.SavedAlbums(ctx, offset)
			if err != nil {
				return savedPage{}, err
			}
			out := savedPage{raw: len(p.Items), total: p.Total, more: p.Next != ""}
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

type passResult struct {
	firstTotal int
	lastTotal  int
	added      int // catalog entries newly stored or with a new added_at
	skipped    int // entries without a usable catalog object
}

// syncSaved mirrors a saved-items list, which Spotify returns newest first.
//
// An incremental pass reads pages until it meets an item already stored with
// the same added_at. Removals are invisible to it, so it compares Spotify's
// total with the total remembered from the last full pass plus what it just
// added; any difference means something was removed (or re-saved) and a full
// pass follows. Comparing totals rather than local row counts keeps entries
// that cannot be stored (null or local items) from forcing a full pass on
// every run.
//
// A full pass deletes local rows Spotify no longer lists, but only if the
// read was consistent: the total did not move while paging and every entry
// was seen exactly once (allowing for a known gap, below). Otherwise it
// reads again. If the second read sees exactly what the first did, the list
// did not change and Spotify's total simply disagrees with what it lists (a
// duplicate or hidden entry); that gap is remembered so later passes accept
// it, and deletions go ahead.
func (s *Syncer) syncSaved(ctx context.Context, st *step, src savedSource) error {
	totalKey := "saved." + src.name + ".total"
	gapKey := "saved." + src.name + ".gap"
	st.counts[src.name+"_added"] = 0
	if !s.Full {
		storedTotal, ok, err := s.intState(ctx, totalKey)
		if err != nil {
			return err
		}
		if ok {
			pass, err := s.savedPass(ctx, st, src, false, nil)
			if err != nil {
				return err
			}
			if pass.firstTotal == pass.lastTotal && pass.firstTotal == storedTotal+pass.added {
				if err := store.SetState(ctx, s.DB, totalKey, strconv.Itoa(pass.firstTotal)); err != nil {
					return err
				}
				st.counts[src.name+"_removed"] = 0
				return s.countSaved(ctx, st, src)
			}
		}
	}
	gap, _, err := s.intState(ctx, gapKey)
	if err != nil {
		return err
	}
	var prev *passResult
	var prevSeen map[string]bool
	for attempt := 0; attempt < 2; attempt++ {
		seen := map[string]bool{}
		pass, err := s.savedPass(ctx, st, src, true, seen)
		if err != nil {
			return err
		}
		steady := pass.firstTotal == pass.lastTotal
		observedGap := pass.firstTotal - len(seen) - pass.skipped
		repeated := prev != nil && steady && prev.firstTotal == pass.firstTotal && prev.lastTotal == pass.lastTotal &&
			prev.skipped == pass.skipped && maps.Equal(prevSeen, seen)
		if !steady || (observedGap != gap && !repeated) {
			prev, prevSeen = &pass, seen
			continue
		}
		if observedGap != gap {
			gap = observedGap
			st.warnCode(contract.SavedCountMismatch, nil, "Spotify reports %d saved %s but lists %d; treating the difference as permanent",
				pass.firstTotal, src.name, len(seen)+pass.skipped)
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
		err = s.DB.Tx(ctx, func(tx *sql.Tx) error {
			if err := store.DeleteSaved(ctx, tx, src.kind, gone); err != nil {
				return err
			}
			if err := store.SetState(ctx, tx, gapKey, strconv.Itoa(gap)); err != nil {
				return err
			}
			return store.SetState(ctx, tx, totalKey, strconv.Itoa(pass.firstTotal))
		})
		if err != nil {
			return err
		}
		st.counts[src.name+"_removed"] = len(gone)
		return s.countSaved(ctx, st, src)
	}
	st.warnCode(contract.ChangedDuringRead, nil, "saved %s changed while syncing; removals will be checked next run", src.name)
	return s.countSaved(ctx, st, src)
}

func (s *Syncer) countSaved(ctx context.Context, st *step, src savedSource) error {
	n, err := s.DB.CountSaved(ctx, src.kind)
	st.counts[src.name] = n
	return err
}

func (s *Syncer) intState(ctx context.Context, key string) (int, bool, error) {
	v, err := s.DB.GetState(ctx, key)
	if err != nil || v == "" {
		return 0, false, err
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return 0, false, nil
	}
	return n, true, nil
}

// savedPass reads pages from the newest item, storing each page in one
// transaction. A full pass (full=true) reads everything and, with Syncer.Full
// or on the fallback pass, rewrites known rows too since they were fetched
// anyway; otherwise the pass stops at the first already-stored item.
func (s *Syncer) savedPass(ctx context.Context, st *step, src savedSource, full bool, seen map[string]bool) (passResult, error) {
	var res passResult
	for offset := 0; ; {
		page, err := src.fetch(ctx, offset)
		if err != nil {
			return res, err
		}
		if offset == 0 {
			res.firstTotal = page.total
		}
		res.lastTotal = page.total
		res.skipped += page.raw - len(page.entries)
		var writes []savedEntry
		stop := false
		for _, e := range page.entries {
			known, err := s.DB.HasSaved(ctx, src.kind, e.id, e.addedAt)
			if err != nil {
				return res, err
			}
			if known && !full {
				stop = true
				break
			}
			if seen != nil {
				seen[e.id] = true
			}
			if !known {
				res.added++
			}
			writes = append(writes, e)
		}
		if len(writes) > 0 {
			err := s.DB.Tx(ctx, func(tx *sql.Tx) error {
				for _, e := range writes {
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
				return res, err
			}
		}
		if stop || !page.more || page.raw == 0 {
			st.counts[src.name+"_added"] += res.added
			return res, nil
		}
		offset += page.raw
	}
}

// syncFollowed mirrors followed artists (cursor paging, full objects). Like
// syncSaved, it deletes only after a consistent read.
func (s *Syncer) syncFollowed(ctx context.Context, st *step) error {
	seen := map[string]bool{}
	after := ""
	raw, firstTotal, lastTotal := 0, -1, 0
	for {
		page, err := s.API.FollowedArtists(ctx, after)
		if err != nil {
			return err
		}
		if firstTotal < 0 {
			firstTotal = page.Total
		}
		lastTotal = page.Total
		raw += len(page.Items)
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
	st.counts["followed"] = len(seen)
	if firstTotal != lastTotal || raw != lastTotal {
		st.warnCode(contract.ChangedDuringRead, nil, "followed artists changed while syncing; unfollows will be checked next run")
		return nil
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
	st.counts["followed_removed"] = len(gone)
	return nil
}

// me returns the user, from the database when a sync already stored them
// (unless Full), else from Spotify.
func (s *Syncer) me(ctx context.Context) (*spotify.User, error) {
	if !s.Full {
		id, err := s.DB.GetState(ctx, "me.id")
		if err != nil {
			return nil, err
		}
		if id != "" {
			name, err := s.DB.GetState(ctx, "me.display_name")
			return &spotify.User{ID: id, DisplayName: name}, err
		}
	}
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
