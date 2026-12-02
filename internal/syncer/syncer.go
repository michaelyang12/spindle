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

	"github.com/michaelyang12/spindle/internal/lastfm"
	"github.com/michaelyang12/spindle/internal/spotify"
	"github.com/michaelyang12/spindle/internal/store"
)

// Steps lists the sync steps in the order they run. plays goes first: it is
// one request, and the only data Spotify forgets (after 50 plays), so a rate
// limit hit later in the run must not cost it.
var Steps = []string{"plays", "library", "playlists", "top", "tags"}

// stepKeys lists every count a step reports, so its JSON always has them.
var stepKeys = map[string][]string{
	"library": {"tracks", "tracks_added", "tracks_removed", "albums", "albums_added", "albums_removed",
		"followed", "followed_removed", "artist_lookups", "artist_lookups_skipped", "artists_pending"},
	"playlists": {"playlists", "playlists_updated", "playlists_removed", "playlist_errors", "artist_lookups", "artist_lookups_skipped", "artists_pending"},
	"plays":     {"plays", "plays_added", "plays_maybe_missed", "artist_lookups", "artist_lookups_skipped", "artists_pending"},
	"top":       {"top_captures", "top_skipped", "artist_lookups", "artist_lookups_skipped", "artists_pending"},
	"tags":      {"artist_tags_fetched", "track_tags_fetched", "tags_not_found", "tag_errors", "artists_untagged", "tracks_untagged", "lastfm_requests", "tags_skipped"},
}

const DefaultArtistLookups = store.DefaultArtistLookups

type Syncer struct {
	DB  *store.DB
	API *spotify.Client
	// Log receives one progress line per step, unless OnDone is set; may be
	// nil.
	Log io.Writer
	// OnStart and OnDone, when set, are called as each step starts and
	// finishes.
	OnStart func(step string)
	OnDone  func(StepResult)
	// Full ignores incremental shortcuts, re-reads everything and rewrites
	// every stored row from what Spotify returns.
	Full bool
	// ArtistLookups caps GET /artists/{id} calls per run (0 disables them),
	// since development mode has no batch lookup and quota is per developer
	// account. Artists left over are looked up on later runs.
	ArtistLookups int
	// ForceArtistLookups keeps looking artists up even when Spotify appears
	// to return no genres at all.
	ForceArtistLookups bool
	// LastFM fetches tags in the tags step; nil skips it with a warning.
	LastFM *lastfm.Client
	// TagLookups caps Last.fm tag lookups per run (artists first, then
	// tracks).
	TagLookups int

	lookupsDone int
}

type StepResult struct {
	Step       string         `json:"step"`
	Counts     map[string]int `json:"counts"`
	Warnings   []string       `json:"warnings,omitempty"`
	Requests   int64          `json:"requests"`
	Duration   string         `json:"duration"`
	FinishedAt string         `json:"finished_at"`
	Error      string         `json:"error,omitempty"`
}

// step collects one step's counts and warnings.
type step struct {
	counts   map[string]int
	warnings []string
}

func (st *step) warn(format string, args ...any) {
	st.warnings = append(st.warnings, fmt.Sprintf(format, args...))
}

// CountKeys lists the counts step reports, in a meaningful order.
func CountKeys(step string) []string {
	return slices.Clone(stepKeys[step])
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
// still runs, except after a rate-limit, quota or login error, which stops
// the Spotify steps (and, for rate limits, records when Spotify may be
// called again); the Last.fm tags step still runs. API may be nil when only
// the tags step runs.
func (s *Syncer) Run(ctx context.Context, steps []string) ([]StepResult, error) {
	var results []StepResult
	var errs []error
	limited, stopped := false, false
	var spotifyRequests int64
	s.lookupsDone = 0
	for _, name := range steps {
		if stopped && name != "tags" {
			continue
		}
		if s.OnStart != nil {
			s.OnStart(name)
		}
		start := time.Now()
		before := s.requests()
		st := &step{counts: map[string]int{}}
		for _, k := range stepKeys[name] {
			st.counts[k] = 0
		}
		err := s.runStep(ctx, name, st)
		res := StepResult{
			Step:       name,
			Counts:     st.counts,
			Warnings:   st.warnings,
			Requests:   s.requests() - before,
			Duration:   time.Since(start).Round(time.Millisecond).String(),
			FinishedAt: store.Now(),
		}
		if name != "tags" {
			spotifyRequests += res.Requests
		}
		if err != nil {
			res.Error = err.Error()
			errs = append(errs, fmt.Errorf("%s: %w", name, err))
		}
		if serr := s.recordStep(ctx, res); serr != nil {
			errs = append(errs, serr)
		}
		results = append(results, res)
		if s.OnDone != nil {
			s.OnDone(res)
		} else {
			s.logf("%-10s %s", name, summarize(res))
		}
		var rl *spotify.RateLimitError
		if errors.As(err, &rl) {
			limited, stopped = true, true
			if serr := s.recordRateLimit(ctx, rl); serr != nil {
				errs = append(errs, serr)
			}
		}
		if errors.Is(err, spotify.ErrNotLoggedIn) || errors.Is(err, spotify.ErrReauth) {
			stopped = true
		}
		if ctx.Err() != nil {
			break
		}
	}
	if !limited && spotifyRequests > 0 {
		if err := s.clearRateLimit(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	return results, errors.Join(errs...)
}

func (s *Syncer) requests() int64 {
	if s.API == nil {
		return 0
	}
	return s.API.Requests()
}

// clearRateLimit forgets a recorded back-off once Spotify answers normally
// again (for example after sync --force).
func (s *Syncer) clearRateLimit(ctx context.Context) error {
	return ClearRateLimit(ctx, s.DB)
}

// ClearRateLimit forgets a recorded back-off; call it after Spotify answered
// requests normally.
func ClearRateLimit(ctx context.Context, db *store.DB) error {
	_, err := db.ExecContext(ctx, `DELETE FROM sync_state WHERE key IN ('ratelimit.until', 'ratelimit.reason')`)
	return err
}

func summarize(r StepResult) string {
	parts := []string{CountsSummary(r.Counts), fmt.Sprintf("requests=%d", r.Requests), r.Duration}
	for _, w := range r.Warnings {
		parts = append(parts, "warning: "+w)
	}
	if r.Error != "" {
		parts = append(parts, "error: "+r.Error)
	}
	return strings.TrimSpace(strings.Join(parts, " "))
}

// CountsSummary renders the non-zero counts as sorted key=value pairs.
func CountsSummary(counts map[string]int) string {
	keys := make([]string, 0, len(counts))
	for k, v := range counts {
		if v != 0 {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = fmt.Sprintf("%s=%d", k, counts[k])
	}
	return strings.Join(parts, " ")
}

func (s *Syncer) runStep(ctx context.Context, name string, st *step) error {
	switch name {
	case "library":
		if err := s.syncSavedTracks(ctx, st); err != nil {
			return err
		}
		if err := s.syncSavedAlbums(ctx, st); err != nil {
			return err
		}
		if err := s.syncFollowed(ctx, st); err != nil {
			return err
		}
		return s.lookupArtists(ctx, st)
	case "playlists":
		if err := s.syncPlaylists(ctx, st); err != nil {
			return err
		}
		return s.lookupArtists(ctx, st)
	case "plays":
		if err := s.syncPlays(ctx, st); err != nil {
			return err
		}
		return s.lookupArtists(ctx, st)
	case "top":
		if err := s.syncTop(ctx, st); err != nil {
			return err
		}
		return s.lookupArtists(ctx, st)
	case "tags":
		return s.syncTags(ctx, st)
	}
	return fmt.Errorf("unknown step %q", name)
}

func (s *Syncer) recordStep(ctx context.Context, r StepResult) error {
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return s.DB.Tx(ctx, func(tx *sql.Tx) error {
		if err := store.SetState(ctx, tx, "step."+r.Step+".last_run", string(data)); err != nil {
			return err
		}
		if r.Error == "" {
			return store.SetState(ctx, tx, "step."+r.Step+".ok_at", r.FinishedAt)
		}
		return nil
	})
}

// recordRateLimit remembers when Spotify may be called again, so the next
// run (scheduled or not) does not spend quota during a lockout. Without a
// Retry-After, quota lockouts wait an hour and rate limits a minute.
func (s *Syncer) recordRateLimit(ctx context.Context, rl *spotify.RateLimitError) error {
	return RecordRateLimit(ctx, s.DB, rl)
}

// RecordRateLimit stores when Spotify may be called again after rl, which
// sync (and resolve) respect until then.
func RecordRateLimit(ctx context.Context, db *store.DB, rl *spotify.RateLimitError) error {
	wait := rl.RetryAfter
	if wait == 0 {
		wait = time.Minute
		if rl.Quota {
			wait = time.Hour
		}
	}
	until := time.Now().Add(wait).UTC().Format(time.RFC3339)
	return db.Tx(ctx, func(tx *sql.Tx) error {
		if err := store.SetState(ctx, tx, "ratelimit.until", until); err != nil {
			return err
		}
		return store.SetState(ctx, tx, "ratelimit.reason", rl.Error())
	})
}

// RateLimitedUntil returns the time before which Spotify asked not to be
// called, if that time is still in the future.
func RateLimitedUntil(ctx context.Context, db *store.DB) (time.Time, string, error) {
	v, err := db.GetState(ctx, "ratelimit.until")
	if err != nil || v == "" {
		return time.Time{}, "", err
	}
	t, err := time.Parse(time.RFC3339, v)
	if err != nil || !t.After(time.Now()) {
		return time.Time{}, "", nil
	}
	reason, err := db.GetState(ctx, "ratelimit.reason")
	return t, reason, err
}

// skippable reports whether err concerns a single item (bad ID, gone,
// forbidden, or a server error that outlasted the client's retries), so the
// step can record it and move on. Rate limits, auth and network errors stay
// fatal.
func skippable(err error) bool {
	var ae *spotify.APIError
	return errors.As(err, &ae) && (ae.Status == 400 || ae.Status == 403 || ae.Status == 404 || ae.Status >= 500)
}

// lookupArtists fetches full artist objects (genres, images) for artists
// seen only in simplified form, one request each.
func (s *Syncer) lookupArtists(ctx context.Context, st *step) error {
	defer func() {
		if left, err := s.DB.CountArtistsToFetch(ctx); err == nil {
			st.counts["artists_pending"] = left
		}
	}()
	remaining := s.ArtistLookups - s.lookupsDone
	if remaining <= 0 {
		return nil
	}
	if !s.ForceArtistLookups {
		empty, err := s.DB.GenresLookEmpty(ctx)
		if err != nil {
			return err
		}
		if empty {
			st.counts["artist_lookups_skipped"] = 1
			return nil
		}
	}
	ids, err := s.DB.ArtistsToFetch(ctx, remaining)
	if err != nil {
		return err
	}
	for _, id := range ids {
		a, err := s.API.Artist(ctx, id)
		s.lookupsDone++
		st.counts["artist_lookups"]++
		switch {
		case spotify.IsNotFound(err):
			err = store.MarkArtistMissing(ctx, s.DB, id)
		case skippable(err):
			st.warn("artist %s: %v", id, err)
			err = store.MarkLookupFailed(ctx, s.DB, id)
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

type StepStatus struct {
	Step    string      `json:"step"`
	LastRun *StepResult `json:"last_run"`
	OKAt    string      `json:"ok_at,omitempty"`
}

type Status struct {
	User             string       `json:"user,omitempty"`
	Steps            []StepStatus `json:"steps"`
	RateLimitedUntil string       `json:"rate_limited_until,omitempty"`
	RateLimitReason  string       `json:"rate_limit_reason,omitempty"`
	ArtistsPending   int          `json:"artists_pending"`
	LastPlay         string       `json:"last_play,omitempty"`
	TopCapturedAt    string       `json:"top_captured_at,omitempty"`
}

// ReadStatus summarizes what the last runs of each step recorded.
func ReadStatus(ctx context.Context, db *store.DB) (*Status, error) {
	st := &Status{}
	var err error
	get := func(key string) string {
		if err != nil {
			return ""
		}
		var v string
		v, err = db.GetState(ctx, key)
		return v
	}
	st.User = get("me.display_name")
	if st.User == "" {
		st.User = get("me.id")
	}
	for _, name := range Steps {
		ss := StepStatus{Step: name, OKAt: get("step." + name + ".ok_at")}
		if raw := get("step." + name + ".last_run"); raw != "" {
			var r StepResult
			if json.Unmarshal([]byte(raw), &r) == nil {
				ss.LastRun = &r
			}
		}
		st.Steps = append(st.Steps, ss)
	}
	st.LastPlay = get("plays.last_played_at")
	st.TopCapturedAt = get("top.captured_at")
	if err != nil {
		return nil, err
	}
	until, reason, err := RateLimitedUntil(ctx, db)
	if err != nil {
		return nil, err
	}
	if !until.IsZero() {
		st.RateLimitedUntil, st.RateLimitReason = until.UTC().Format(time.RFC3339), reason
	}
	st.ArtistsPending, err = db.CountArtistsToFetch(ctx)
	return st, err
}
