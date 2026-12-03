package syncer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/michaelyang12/spindle/internal/contract"
	"github.com/michaelyang12/spindle/internal/spotify"
	"github.com/michaelyang12/spindle/internal/store"
)

// Steps lists the sync steps in the order they run. plays goes first: it is
// one request, and the only data Spotify forgets (after 50 plays), so a rate
// limit hit later in the run must not cost it.
var Steps = contract.SyncSteps

// stepKeys lists every count a step reports, in a meaningful order. A step
// sets a count once it has measured it; one it never reached stays unset.
var stepKeys = map[string][]string{
	"library":   {"tracks", "tracks_added", "tracks_removed", "albums", "albums_added", "albums_removed", "followed", "followed_removed"},
	"playlists": {"playlists", "playlists_updated", "playlists_removed", "playlist_errors"},
	"plays":     {"plays", "plays_added"},
	"top":       {"top_captures"},
}

const DefaultArtistLookups = store.DefaultArtistLookups

// How often a plain sync re-reads each step (the sync policy, G5); plays
// run every time, since Spotify only keeps the last 50.
const (
	LibraryEvery   = contract.LibraryEvery
	PlaylistsEvery = contract.PlaylistsEvery
	TopEvery       = contract.TopEvery
)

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
	// Describe turns a step's error into what the contract reports; nil
	// uses a minimal classification.
	Describe func(error) contract.EmbeddedError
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

	lookups Lookups
	// exhausted holds the back-offs recorded during this run, by bucket (""
	// for the app-wide one).
	exhausted map[string]Backoff
}

// StepResult is one requested step of a run.
type StepResult struct {
	Step   string
	Status string // contract.StepOK, StepError or StepSkipped
	Skip   *Skip
	// Err is why the step failed (status error).
	Err error
	// Counts holds what the step measured (stepKeys); a count it did not
	// reach is absent.
	Counts     map[string]int
	Warnings   []Warning
	Requests   contract.RequestCounts
	Duration   time.Duration
	FinishedAt time.Time
	// Waits are the client's waits during the step.
	Waits []spotify.Wait
	// Contract is the step as the contract reports it; sync status reads
	// it back as the step's last run.
	Contract contract.SyncStepResult
}

// Skip says why a step did not run (G5).
type Skip struct {
	Reason string
	// Code is what the skip counts as when the run's exit code is chosen;
	// "" for not_due.
	Code    contract.Code
	DueAt   time.Time
	Backoff *Backoff
	// StoppedBy is the step whose failure stopped the run, "" when it
	// stopped before its first step.
	StoppedBy string
	// Err is the error the skip stands for (nil for not_due).
	Err error
}

// Warning is something a step noticed that does not fail it. Code is ""
// for a warning only people are told about.
type Warning struct {
	Step    string
	Code    contract.Code
	Message string
	Details map[string]any
}

// step collects one step's counts and warnings.
type step struct {
	name     string
	counts   map[string]int
	warnings []Warning
}

func (st *step) warn(format string, args ...any) {
	st.warnings = append(st.warnings, Warning{Step: st.name, Message: fmt.Sprintf(format, args...)})
}

func (st *step) warnCode(code contract.Code, details map[string]any, format string, args ...any) {
	st.warnings = append(st.warnings, Warning{Step: st.name, Code: code, Message: fmt.Sprintf(format, args...), Details: details})
}

// CountKeys lists the counts step reports, in a meaningful order.
func CountKeys(step string) []string {
	return slices.Clone(stepKeys[step])
}

func ValidateSteps(only []string) ([]string, error) {
	if len(only) == 0 {
		return slices.Clone(Steps), nil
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

// Run executes the given steps and reports every one of them (G5). A
// failing step is recorded and the next one still runs. A rate limit stops
// the run; a quota error stops only the steps reading from that bucket.
// Either is recorded, and later runs skip what it blocks until then
// (unless Force). Steps not due yet are skipped unless Full or Explicit. A
// login, configuration, access or interrupt failure stops the run. The
// error is the run's (RunError), joined with any bookkeeping failure.
func (s *Syncer) Run(ctx context.Context, steps []string) ([]StepResult, error) {
	s.lookups = Lookups{Cap: s.ArtistLookups}
	s.exhausted = map[string]Backoff{}
	var results []StepResult
	var errs []error
	var stop *Skip
	for _, name := range steps {
		if stop != nil {
			results = append(results, s.finishSkip(ctx, name, *stop, &errs))
			continue
		}
		skip, err := s.skip(ctx, name)
		if err != nil {
			// The step is still reported, as failing before any request.
			res := StepResult{Step: name, Status: contract.StepError, Err: err, Counts: map[string]int{}, FinishedAt: time.Now()}
			s.finish(ctx, &res, &errs)
			results = append(results, res)
			continue
		}
		if skip != nil {
			results = append(results, s.finishSkip(ctx, name, *skip, &errs))
			continue
		}
		res := s.runOne(ctx, name, &errs)
		results = append(results, res)
		stop = s.stopAfter(ctx, res)
	}
	if err := ClearRateLimits(context.WithoutCancel(ctx), s.DB, s.API, recordedScopes(s.exhausted)...); err != nil {
		errs = append(errs, err)
	}
	return results, errors.Join(append([]error{RunError(results)}, errs...)...)
}

func recordedScopes(m map[string]Backoff) []string {
	var out []string
	for b := range m {
		out = append(out, b)
	}
	return out
}

// runOne runs one step and records its result.
func (s *Syncer) runOne(ctx context.Context, name string, errs *[]error) StepResult {
	if s.OnStart != nil {
		s.OnStart(name)
	}
	start := time.Now()
	sentBefore, waitsBefore := s.sent(), len(s.waits())
	st := &step{name: name, counts: map[string]int{}}
	err := s.runStep(ctx, name, st)
	res := StepResult{Step: name, Status: contract.StepOK, Counts: st.counts, Warnings: st.warnings,
		Requests: s.sent().Sub(sentBefore), Duration: time.Since(start), FinishedAt: time.Now(), Waits: s.waits()[waitsBefore:]}
	if err != nil {
		res.Status, res.Err = contract.StepError, err
	}
	var rl *spotify.RateLimitError
	if errors.As(err, &rl) {
		b, rerr := recordRateLimit(context.WithoutCancel(ctx), s.DB, rl)
		if rerr != nil {
			*errs = append(*errs, rerr)
		}
		s.exhausted[rl.Bucket] = b
	}
	s.finish(ctx, &res, errs)
	return res
}

// finishSkip reports and records a skipped step.
func (s *Syncer) finishSkip(ctx context.Context, name string, skip Skip, errs *[]error) StepResult {
	res := StepResult{Step: name, Status: contract.StepSkipped, Skip: &skip}
	s.finish(ctx, &res, errs)
	return res
}

func (s *Syncer) finish(ctx context.Context, res *StepResult, errs *[]error) {
	res.Contract = s.contractStep(*res)
	if err := recordStep(context.WithoutCancel(ctx), s.DB, *res); err != nil {
		*errs = append(*errs, err)
	}
	if s.OnDone != nil {
		s.OnDone(*res)
	} else {
		s.logf("%-10s %s", res.Step, summarize(*res))
	}
}

// stopAfter is the skip every later step gets once res stopped the run:
// after a rate limit or an account quota (which hold every request), or a
// failure that no later step would get past (login, configuration, access,
// an interrupt, which also cancels ctx). nil means the run goes on.
func (s *Syncer) stopAfter(ctx context.Context, res StepResult) *Skip {
	if res.Status != contract.StepError {
		return nil
	}
	if b, ok := s.exhausted[""]; ok {
		reason, code := contract.SkipStoppedAfterRateLimit, contract.RateLimited
		if b.Cause == string(contract.QuotaExceeded) {
			reason, code = contract.SkipBucketExhausted, contract.QuotaExceeded
		}
		return &Skip{Reason: reason, Code: code, Backoff: &b, StoppedBy: res.Step, Err: res.Err}
	}
	code := res.Contract.Error.Code
	if ctx.Err() != nil && !StopsRun(code) {
		code = contract.Interrupted
	}
	if StopsRun(code) {
		return &Skip{Reason: contract.SkipStoppedAfterError, Code: code, StoppedBy: res.Step, Err: res.Err}
	}
	return nil
}

// StopsRun reports whether a step failing with code ends the run
// (skip reason stopped_after_error).
func StopsRun(code contract.Code) bool {
	switch code {
	case contract.AuthRequired, contract.ConfigMissing, contract.ConfigInvalid, contract.Forbidden, contract.Interrupted:
		return true
	}
	return false
}

// BackedOffError is a step that a back-off recorded before the run held
// back.
type BackedOffError struct {
	Step    string
	Backoff Backoff
}

func (e *BackedOffError) Error() string {
	return fmt.Sprintf("%s: not calling Spotify until %s (%s)", e.Step, e.Backoff.Until.Local().Format("2006-01-02 15:04"), e.Backoff.Reason)
}

// skip says why a step should not run now, or nil if it should: not due
// yet, its bucket used up earlier in this run, or a recorded back-off.
func (s *Syncer) skip(ctx context.Context, name string) (*Skip, error) {
	bucket := stepBucket[name]
	if !s.Full && !s.Explicit && contract.StepMinInterval[name] > 0 {
		read, err := store.StepReadAt(ctx, s.DB, name)
		if err != nil {
			return nil, err
		}
		if due := read.Add(contract.StepMinInterval[name]); !read.IsZero() && time.Now().Before(due) {
			return &Skip{Reason: contract.SkipNotDue, DueAt: due}, nil
		}
	}
	// A back-off for every request recorded in this run stopped it
	// (stopAfter); one for this step's bucket skips only this step.
	if b, ok := s.exhausted[bucket]; ok {
		rl := &spotify.RateLimitError{Quota: true, Bucket: b.Bucket, RetryAfter: b.RetryAfter, Message: b.Reason}
		return &Skip{Reason: contract.SkipBucketExhausted, Code: contract.QuotaExceeded, Backoff: &b,
			Err: fmt.Errorf("%s: %w", name, rl)}, nil
	}
	if s.Force {
		return nil, nil
	}
	b, ok, err := BackedOff(ctx, s.DB, bucket)
	if err != nil || !ok {
		return nil, err
	}
	return &Skip{Reason: contract.SkipBackedOff, Code: contract.BackedOff, Backoff: &b, Err: &BackedOffError{Step: name, Backoff: b}}, nil
}

// RunError is the error a run with these results fails with (G5): none
// when every step is ok or not due; else that of the first non-ok step in
// step order when every non-ok step is retry-class (exit 75), and
// otherwise that of the first step that is not.
func RunError(results []StepResult) error {
	var first, firstFinal error
	for _, r := range results {
		code, err := r.failure()
		if err == nil {
			continue
		}
		if first == nil {
			first = err
		}
		if firstFinal == nil && code.ExitCode() != contract.ExitRetryLater {
			firstFinal = err
		}
	}
	if firstFinal != nil {
		return firstFinal
	}
	return first
}

// failure is the code and error a step counts as for the run's exit code;
// a nil error for an ok or not-due step.
func (r StepResult) failure() (contract.Code, error) {
	switch {
	case r.Status == contract.StepError:
		return r.Contract.Error.Code, fmt.Errorf("%s: %w", r.Step, r.Err)
	case r.Skip != nil && r.Skip.Reason != contract.SkipNotDue:
		return r.Skip.Code, r.Skip.Err
	}
	return "", nil
}

// Outcome is the run's outcome (G5): complete when every step is ok or not
// due, none when no step is ok, and partial otherwise.
func Outcome(results []StepResult) string {
	ok, failed := 0, 0
	for _, r := range results {
		if r.Status == contract.StepOK {
			ok++
		}
		if _, err := r.failure(); err != nil {
			failed++
		}
	}
	switch {
	case failed == 0 && len(results) > 0:
		return contract.OutcomeComplete
	case ok == 0:
		return contract.OutcomeNone
	}
	return contract.OutcomePartial
}

// SkipAll reports every step as skipped for one reason, for a run that
// stopped before its first step (no login, no client ID).
func SkipAll(steps []string, skip Skip) []StepResult {
	out := make([]StepResult, len(steps))
	for i, name := range steps {
		sk := skip
		out[i] = StepResult{Step: name, Status: contract.StepSkipped, Skip: &sk}
		out[i].Contract = contractStepWith(out[i], nil)
	}
	return out
}

func (s *Syncer) sent() contract.RequestCounts {
	if s.API == nil {
		return contract.RequestCounts{ByBucket: map[string]int64{}}
	}
	n, by := s.API.Sent()
	return contract.RequestCounts{Sent: n, ByBucket: by}
}

func (s *Syncer) waits() []spotify.Wait {
	if s.API == nil {
		return nil
	}
	return s.API.Waits()
}

func (s *Syncer) runStep(ctx context.Context, name string, st *step) error {
	var err error
	switch name {
	case "library":
		err = s.syncLibrary(ctx, st)
	case "playlists":
		err = s.syncPlaylists(ctx, st)
	case "plays":
		err = s.syncPlays(ctx, st)
	case "top":
		err = s.syncTop(ctx, st)
	default:
		return fmt.Errorf("unknown step %q", name)
	}
	if err != nil {
		return err
	}
	return s.lookupArtists(ctx, st)
}

func (s *Syncer) syncLibrary(ctx context.Context, st *step) error {
	if err := s.syncSavedTracks(ctx, st); err != nil {
		return err
	}
	if err := s.syncSavedAlbums(ctx, st); err != nil {
		return err
	}
	return s.syncFollowed(ctx, st)
}

// isQuota reports whether err is a quota error for bucket.
func isQuota(err error, bucket string) bool {
	var rl *spotify.RateLimitError
	return errors.As(err, &rl) && rl.Quota && rl.Bucket == bucket
}
