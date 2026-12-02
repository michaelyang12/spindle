package syncer

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/michaelyang12/spindle/internal/spotify"
	"github.com/michaelyang12/spindle/internal/store"
)

// Steps lists the sync steps in the order they run.
var Steps = []string{"library", "playlists"}

const DefaultArtistLookups = 300

type Syncer struct {
	DB  *store.DB
	API *spotify.Client
	// Log receives one progress line per step; may be nil.
	Log io.Writer
	// Full ignores incremental shortcuts and re-reads everything.
	Full bool
	// ArtistLookups caps GET /artists/{id} calls per run (0 disables them),
	// since development mode has no batch lookup and quota is per developer
	// account. Artists left over are looked up on later runs.
	ArtistLookups int

	lookupsDone int
}

type StepResult struct {
	Step     string         `json:"step"`
	Counts   map[string]int `json:"counts"`
	Requests int64          `json:"requests"`
	Duration string         `json:"duration"`
	Error    string         `json:"error,omitempty"`
}

func ValidateSteps(only []string) ([]string, error) {
	if len(only) == 0 {
		return Steps, nil
	}
	var out []string
	for _, s := range only {
		for _, part := range strings.Split(s, ",") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			if !slices.Contains(Steps, part) {
				return nil, fmt.Errorf("unknown sync step %q (steps: %s)", part, strings.Join(Steps, ", "))
			}
			if !slices.Contains(out, part) {
				out = append(out, part)
			}
		}
	}
	slices.SortFunc(out, func(a, b string) int { return slices.Index(Steps, a) - slices.Index(Steps, b) })
	return out, nil
}

func (s *Syncer) logf(format string, args ...any) {
	if s.Log != nil {
		fmt.Fprintf(s.Log, format+"\n", args...)
	}
}

// Run executes the given steps. A failing step is recorded and the next one
// still runs, except after a rate-limit or quota error, which stops the run.
func (s *Syncer) Run(ctx context.Context, steps []string) ([]StepResult, error) {
	var results []StepResult
	var errs []error
	s.lookupsDone = 0
	for _, step := range steps {
		start := time.Now()
		before := s.API.Requests()
		counts := map[string]int{}
		err := s.runStep(ctx, step, counts)
		res := StepResult{
			Step:     step,
			Counts:   counts,
			Requests: s.API.Requests() - before,
			Duration: time.Since(start).Round(time.Millisecond).String(),
		}
		if err != nil {
			res.Error = err.Error()
			errs = append(errs, fmt.Errorf("%s: %w", step, err))
		}
		if serr := s.recordStep(ctx, res); serr != nil {
			errs = append(errs, serr)
		}
		results = append(results, res)
		s.logf("%-10s %s", step, summarize(res))
		var rl *spotify.RateLimitError
		if errors.As(err, &rl) || errors.Is(err, spotify.ErrNotLoggedIn) || errors.Is(err, spotify.ErrReauth) || ctx.Err() != nil {
			break
		}
	}
	return results, errors.Join(errs...)
}

func summarize(r StepResult) string {
	keys := make([]string, 0, len(r.Counts))
	for k := range r.Counts {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	parts := make([]string, 0, len(keys)+2)
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s=%d", k, r.Counts[k]))
	}
	parts = append(parts, fmt.Sprintf("requests=%d", r.Requests), r.Duration)
	if r.Error != "" {
		parts = append(parts, "error: "+r.Error)
	}
	return strings.Join(parts, " ")
}

func (s *Syncer) runStep(ctx context.Context, step string, counts map[string]int) error {
	switch step {
	case "library":
		if err := s.syncSavedTracks(ctx, counts); err != nil {
			return err
		}
		if err := s.syncSavedAlbums(ctx, counts); err != nil {
			return err
		}
		if err := s.syncFollowed(ctx, counts); err != nil {
			return err
		}
		return s.lookupArtists(ctx, counts)
	case "playlists":
		if err := s.syncPlaylists(ctx, counts); err != nil {
			return err
		}
		return s.lookupArtists(ctx, counts)
	}
	return fmt.Errorf("unknown step %q", step)
}

func (s *Syncer) recordStep(ctx context.Context, r StepResult) error {
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return s.DB.Tx(ctx, func(tx *sql.Tx) error {
		now := store.Now()
		if err := store.SetState(ctx, tx, "step."+r.Step+".last_run", string(data)); err != nil {
			return err
		}
		if r.Error == "" {
			return store.SetState(ctx, tx, "step."+r.Step+".ok_at", now)
		}
		return nil
	})
}

// lookupArtists fetches full artist objects (genres, images) for artists
// seen only in simplified form, one request each.
func (s *Syncer) lookupArtists(ctx context.Context, counts map[string]int) error {
	if remaining := s.ArtistLookups - s.lookupsDone; remaining > 0 {
		ids, err := s.DB.ArtistsToFetch(ctx, remaining)
		if err != nil {
			return err
		}
		if err := s.fetchArtists(ctx, ids, counts); err != nil {
			return err
		}
	}
	left, err := s.DB.CountArtistsToFetch(ctx)
	if err != nil {
		return err
	}
	counts["artists_pending"] = left
	return nil
}

func (s *Syncer) fetchArtists(ctx context.Context, ids []string, counts map[string]int) error {
	for _, id := range ids {
		a, err := s.API.Artist(ctx, id)
		s.lookupsDone++
		counts["artist_lookups"]++
		if spotify.IsNotFound(err) {
			if err := store.MarkArtistMissing(ctx, s.DB, id); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		if a.ID == "" {
			a.ID = id
		}
		if err := store.UpsertArtist(ctx, s.DB, a); err != nil {
			return err
		}
	}
	return nil
}
