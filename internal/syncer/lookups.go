package syncer

import (
	"context"
	"errors"

	"github.com/michaelyang12/spindle/internal/contract"
	"github.com/michaelyang12/spindle/internal/spotify"
	"github.com/michaelyang12/spindle/internal/store"
)

// Lookups are the run's artist lookups (GET /artists/{id}), which every
// step makes under one per-run cap.
type Lookups struct {
	Cap      int
	Done     int
	Failed   int
	Attempts int // steps that reached their lookups
	// Paused is why lookups were held back: catalog_backed_off,
	// catalog_quota_exceeded or no_genres; "" when they were not.
	Paused string
}

// LookupStats reports the artist lookups of the last Run.
func (s *Syncer) LookupStats() Lookups { return s.lookups }

// skippable reports whether err concerns a single item (bad ID, gone,
// forbidden, or a server error that outlasted the client's retries), so the
// step can record it and move on. Rate limits, auth and network errors stay
// fatal.
func skippable(err error) bool {
	var ae *spotify.APIError
	return errors.As(err, &ae) && (ae.Status == 400 || ae.Status == 403 || ae.Status == 404 || ae.Status >= 500)
}

// lookupPause says why lookups must wait now, or "".
func (s *Syncer) lookupPause(ctx context.Context) (string, error) {
	if _, ok := s.exhausted[spotify.BucketCatalog]; ok {
		return "catalog_quota_exceeded", nil
	}
	if !s.Force {
		_, ok, err := BackedOff(ctx, s.DB, spotify.BucketCatalog)
		if err != nil {
			return "", err
		}
		if ok {
			return "catalog_backed_off", nil
		}
	}
	if s.ForceArtistLookups {
		return "", nil
	}
	empty, err := s.DB.GenresLookEmpty(ctx)
	if err != nil || !empty {
		return "", err
	}
	return "no_genres", nil
}

// lookupArtists fetches full artist objects (genres, images) for artists
// seen only in simplified form, one request each. A catalog quota pauses
// them for the rest of the run (warning artist_lookups_paused); the step's
// own data is stored.
func (s *Syncer) lookupArtists(ctx context.Context, st *step) error {
	s.lookups.Attempts++
	remaining := s.ArtistLookups - s.lookups.Done
	if remaining <= 0 {
		return nil
	}
	pause, err := s.lookupPause(ctx)
	if err != nil || pause != "" {
		s.lookups.Paused = pause
		return err
	}
	ids, err := s.DB.ArtistsToFetch(ctx, remaining)
	if err != nil {
		return err
	}
	for _, id := range ids {
		a, err := s.API.Artist(ctx, id)
		s.lookups.Done++
		switch {
		case spotify.IsNotFound(err):
			err = store.MarkArtistMissing(ctx, s.DB, id)
		case skippable(err):
			s.lookups.Failed++
			st.warn("artist %s: %v", id, err)
			err = store.MarkLookupFailed(ctx, s.DB, id)
		case isQuota(err, spotify.BucketCatalog):
			var rl *spotify.RateLimitError
			errors.As(err, &rl)
			b, rerr := recordRateLimit(ctx, s.DB, rl)
			s.exhausted[spotify.BucketCatalog] = b
			s.lookups.Paused = "catalog_quota_exceeded"
			st.warnCode(contract.ArtistLookupsPaused, map[string]any{"step": st.name, "until": contract.Time(b.Until)},
				"artist lookups paused: Spotify reports the catalog quota used up until %s (local time)", b.Until.Local().Format("2006-01-02 15:04"))
			return rerr
		case err != nil:
			return err
		default:
			if a.ID == "" {
				a.ID = id
			}
			err = store.UpsertArtist(ctx, s.DB, a)
		}
		if err != nil {
			return err
		}
	}
	return nil
}
