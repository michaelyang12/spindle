package syncer

import (
	"context"
	"database/sql"
	"time"

	"github.com/michaelyang12/spindle/internal/store"
)

// syncPlays stores the recently-played list. Spotify only exposes the last
// 50 plays and paging back further is not possible, so one request is all
// there is; plays already stored are ignored. If every returned play is
// newer than the newest stored one, plays in between were probably missed.
func (s *Syncer) syncPlays(ctx context.Context, st *step) error {
	page, err := s.API.RecentlyPlayed(ctx, 0)
	if err != nil {
		return err
	}
	last, err := s.DB.GetState(ctx, "plays.last_played_at")
	if err != nil {
		return err
	}
	newest, oldest := last, ""
	err = s.DB.Tx(ctx, func(tx *sql.Tx) error {
		for i := range page.Items {
			h := &page.Items[i]
			if !h.Track.IsCatalogTrack() {
				continue
			}
			at, err := store.NormalizePlayedAt(h.PlayedAt)
			if err != nil {
				return err
			}
			if err := store.UpsertTrack(ctx, tx, &h.Track); err != nil {
				return err
			}
			var ctxURI string
			if h.Context != nil {
				ctxURI = h.Context.URI
			}
			added, err := store.InsertPlay(ctx, tx, at, h.Track.ID, ctxURI)
			if err != nil {
				return err
			}
			if added {
				st.counts["plays_added"]++
			}
			newest = max(newest, at)
			if oldest == "" || at < oldest {
				oldest = at
			}
		}
		if newest != last {
			return store.SetState(ctx, tx, "plays.last_played_at", newest)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if last != "" && oldest > last && len(page.Items) >= 50 {
		st.counts["plays_maybe_missed"] = 1
		st.warn("50 or more plays since the last sync and Spotify only returns the last 50, so plays between %s and %s may be missing (sync more often: spindle schedule install)", last, oldest)
		if err := store.RecordPlayGap(ctx, s.DB, last, oldest); err != nil {
			return err
		}
	}
	n, err := s.DB.CountPlays(ctx)
	st.counts["plays"] = n
	return err
}

// TopEvery is how often top items are captured; Spotify recomputes them
// roughly daily.
const TopEvery = 20 * time.Hour

// syncTop captures the top 50 artists and tracks for each time range, at most
// once per TopEvery unless Full or Explicit (sync --only top), storing a
// capture only when the ranking moved.
func (s *Syncer) syncTop(ctx context.Context, st *step) error {
	if !s.Full && !s.Explicit {
		last, err := s.DB.GetState(ctx, "top.captured_at")
		if err != nil {
			return err
		}
		if t, err := time.Parse(time.RFC3339, last); err == nil && time.Since(t) < TopEvery {
			st.counts["top_skipped"] = 1
			return nil
		}
	}
	// Milliseconds keep two captures (say, two --full runs) apart.
	now := time.Now().UTC().Format(store.MilliTime)
	for _, r := range store.TopRanges {
		artists, err := s.API.TopArtists(ctx, r, 0)
		if err != nil {
			return err
		}
		tracks, err := s.API.TopTracks(ctx, r, 0)
		if err != nil {
			return err
		}
		err = s.DB.Tx(ctx, func(tx *sql.Tx) error {
			var aids, tids []string
			for i := range artists.Items {
				a := &artists.Items[i]
				if a.ID == "" {
					continue
				}
				if err := store.UpsertArtist(ctx, tx, a); err != nil {
					return err
				}
				aids = append(aids, a.ID)
			}
			for i := range tracks.Items {
				t := &tracks.Items[i]
				if !t.IsCatalogTrack() {
					continue
				}
				if err := store.UpsertTrack(ctx, tx, t); err != nil {
					return err
				}
				tids = append(tids, t.ID)
			}
			for kind, ids := range map[string][]string{"artist": aids, "track": tids} {
				added, err := store.CaptureTop(ctx, tx, kind, r, ids, now)
				if err != nil {
					return err
				}
				if added {
					st.counts["top_captures"]++
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	return store.SetState(ctx, s.DB, "top.captured_at", now)
}
