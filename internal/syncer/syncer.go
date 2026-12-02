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
	// Force ignores recorded back-offs.
	Force bool
	// Explicit means the steps were named (sync --only): they run even when
	// not due.
	Explicit bool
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
	// blocked marks buckets Spotify reported used up during this run;
	// recorded lists the back-offs recorded during it.
	blocked  map[string]bool
	recorded []string
}

type StepResult struct {
	Step       string         `json:"step"`
	Counts     map[string]int `json:"counts"`
	Warnings   []string       `json:"warnings,omitempty"`
	Requests   int64          `json:"requests"`
	Duration   string         `json:"duration"`
	FinishedAt string         `json:"finished_at"`
	Error      string         `json:"error,omitempty"`
	// Skipped says why the step did not run (a back-off, or not due).
	Skipped string `json:"skipped,omitempty"`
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

// stepBucket is the quota bucket each Spotify step reads from (artist
// lookups, in every step, read from spotify.BucketCatalog).
var stepBucket = map[string]string{
	"plays":     spotify.BucketPlays,
	"library":   spotify.BucketLibrary,
	"playlists": spotify.BucketPlaylists,
	"top":       spotify.BucketTop,
}

// LibraryEvery and PlaylistsEvery are how often a plain sync re-reads saved
// items and playlists; plays run every time, since Spotify only keeps the
// last 50, and top items follow TopEvery. Plan check, apply and undo read
// the playlists they change themselves.
const (
	LibraryEvery   = 12 * time.Hour
	PlaylistsEvery = 12 * time.Hour
)

var stepEvery = map[string]time.Duration{"library": LibraryEvery, "playlists": PlaylistsEvery}

// Run executes the given steps. A failing step is recorded and the next one
// still runs. A rate limit stops the Spotify steps; a quota error stops only
// the steps reading from that quota bucket. Either is recorded, and later
// runs skip what it blocks until then (unless Force). Steps not due yet
// (stepEvery) are skipped unless Full or Explicit. After a login error only
// the Last.fm tags step runs. API may be nil when only the tags step runs.
func (s *Syncer) Run(ctx context.Context, steps []string) ([]StepResult, error) {
	var results []StepResult
	var errs []error
	stopped := false
	s.lookupsDone, s.blocked, s.recorded = 0, map[string]bool{}, nil
	for _, name := range steps {
		if stopped && name != "tags" {
			continue
		}
		if why, off, err := s.skip(ctx, name); err != nil {
			errs = append(errs, err)
			continue
		} else if why != "" {
			// A step asked for by name and held back by Spotify is a
			// failure to report; one skipped in a plain run is not.
			if off != nil && s.Explicit {
				errs = append(errs, &BackedOffError{Step: name, Backoff: *off})
			}
			res := StepResult{Step: name, Counts: map[string]int{}, Skipped: why, FinishedAt: store.Now()}
			results = append(results, res)
			if s.OnDone != nil {
				s.OnDone(res)
			} else {
				s.logf("%-10s skipped: %s", name, why)
			}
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
			if serr := s.noteLimit(ctx, rl); serr != nil {
				errs = append(errs, serr)
			}
			stopped = rl.Bucket == ""
		}
		if errors.Is(err, spotify.ErrNotLoggedIn) || errors.Is(err, spotify.ErrReauth) {
			stopped = true
		}
		if ctx.Err() != nil {
			break
		}
	}
	if err := ClearRateLimits(ctx, s.DB, s.API, s.recorded...); err != nil {
		errs = append(errs, err)
	}
	return results, errors.Join(errs...)
}

// BackedOffError is a step named to run (sync --only) that a recorded
// back-off held back.
type BackedOffError struct {
	Step    string
	Backoff Backoff
}

func (e *BackedOffError) Error() string {
	return fmt.Sprintf("%s: not calling Spotify until %s (%s)", e.Step, e.Backoff.Until.Local().Format("2006-01-02 15:04"), e.Backoff.Reason)
}

// skip says why a step should not run now, or "" if it should; off is the
// back-off holding it back, if that is why.
func (s *Syncer) skip(ctx context.Context, name string) (why string, off *Backoff, err error) {
	bucket := stepBucket[name]
	if bucket == "" {
		return "", nil, nil
	}
	if s.blocked[bucket] {
		return "Spotify reported its " + bucket + " quota used up earlier in this run", nil, nil
	}
	if !s.Force {
		b, ok, err := BackedOff(ctx, s.DB, bucket)
		if err != nil {
			return "", nil, err
		}
		if ok {
			return fmt.Sprintf("not calling Spotify until %s (%s); --force overrides", b.Until.Local().Format("2006-01-02 15:04"), b.Reason), &b, nil
		}
	}
	every := stepEvery[name]
	if every == 0 || s.Full || s.Explicit {
		return "", nil, nil
	}
	ok, err := s.DB.GetState(ctx, "step."+name+".ok_at")
	if err != nil {
		return "", nil, err
	}
	if t, err := time.Parse(time.RFC3339, ok); err == nil && time.Since(t) < every {
		return fmt.Sprintf("synced %s ago; runs every %s (--only %s runs it now)", time.Since(t).Round(time.Minute), every, name), nil, nil
	}
	return "", nil, nil
}

// noteLimit records a rate limit or quota error, and for a quota error
// blocks its bucket for the rest of the run.
func (s *Syncer) noteLimit(ctx context.Context, rl *spotify.RateLimitError) error {
	s.recorded = append(s.recorded, rl.Bucket)
	if rl.Bucket != "" {
		s.blocked[rl.Bucket] = true
	}
	return RecordRateLimit(ctx, s.DB, rl)
}

// catalogBlocked reports whether artist lookups must wait.
func (s *Syncer) catalogBlocked(ctx context.Context) (bool, error) {
	if s.blocked[spotify.BucketCatalog] {
		return true, nil
	}
	if s.Force {
		return false, nil
	}
	_, ok, err := BackedOff(ctx, s.DB, spotify.BucketCatalog)
	return ok, err
}

func (s *Syncer) requests() int64 {
	if s.API == nil {
		return 0
	}
	return s.API.Requests()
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
	if blocked, err := s.catalogBlocked(ctx); err != nil || blocked {
		if blocked {
			st.counts["artist_lookups_skipped"] = 1
		}
		return err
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
		case isQuota(err, spotify.BucketCatalog):
			// The step's own data is stored; lookups wait for the quota.
			st.warn("artist lookups paused: %v", err)
			var rl *spotify.RateLimitError
			errors.As(err, &rl)
			return s.noteLimit(ctx, rl)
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
	User  string       `json:"user,omitempty"`
	Steps []StepStatus `json:"steps"`
	// RateLimitedUntil and RateLimitReason are the latest-ending back-off;
	// Backoffs lists each (per quota bucket, or app-wide).
	RateLimitedUntil string    `json:"rate_limited_until,omitempty"`
	RateLimitReason  string    `json:"rate_limit_reason,omitempty"`
	Backoffs         []Backoff `json:"backoffs"`
	ArtistsPending   int       `json:"artists_pending"`
	LastPlay         string    `json:"last_play,omitempty"`
	TopCapturedAt    string    `json:"top_captured_at,omitempty"`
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
	if st.Backoffs, err = Backoffs(ctx, db); err != nil {
		return nil, err
	}
	for _, b := range st.Backoffs {
		if u := b.Until.UTC().Format(time.RFC3339); u > st.RateLimitedUntil {
			st.RateLimitedUntil, st.RateLimitReason = u, b.Reason
		}
	}
	if st.Backoffs == nil {
		st.Backoffs = []Backoff{}
	}
	st.ArtistsPending, err = db.CountArtistsToFetch(ctx)
	return st, err
}

// isQuota reports whether err is a quota error for bucket.
func isQuota(err error, bucket string) bool {
	var rl *spotify.RateLimitError
	return errors.As(err, &rl) && rl.Quota && rl.Bucket == bucket
}
