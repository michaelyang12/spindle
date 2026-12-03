package syncer

import (
	"context"
	"database/sql"
	"time"

	"github.com/michaelyang12/spindle/internal/contract"
	"github.com/michaelyang12/spindle/internal/store"
)

// localTime renders a stored timestamp in local time for messages.
func localTime(s string) string {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return s
	}
	return t.Local().Format("2006-01-02 15:04")
}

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
	st.counts["plays_added"] = 0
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
		st.warnCode(contract.PlaysMaybeMissed,
			map[string]any{"step": st.name, "after": contract.StoredTime(last), "before": contract.StoredTime(oldest)},
			"50 or more plays since the last sync and Spotify only returns the last 50, so plays between %s and %s (local time) may be missing",
			localTime(last), localTime(oldest))
		if err := store.RecordPlayGap(ctx, s.DB, last, oldest); err != nil {
			return err
		}
	}
	n, err := s.DB.CountPlays(ctx)
	st.counts["plays"] = n
	return err
}

// syncTop captures the top 50 artists and tracks for each time range,
// storing a capture only when the ranking moved. Spotify recomputes them
// roughly daily, so a plain sync runs the step at most every TopEvery.
func (s *Syncer) syncTop(ctx context.Context, st *step) error {
	st.counts["top_captures"] = 0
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
	return store.SetState(ctx, s.DB, store.TopCapturedKey, now)
}
