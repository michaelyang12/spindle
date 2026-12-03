package syncer_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/michaelyang12/spindle/internal/contract"
	"github.com/michaelyang12/spindle/internal/fakespotify"
	"github.com/michaelyang12/spindle/internal/spotify"
	"github.com/michaelyang12/spindle/internal/syncer"
)

// A quota error stops only its bucket: the library step fails and is
// recorded, the playlists step still runs, and a later run skips only the
// library. A rate limit (no quota reason) stops every Spotify step.
func TestQuotaStopsItsBucketAndIsRecorded(t *testing.T) {
	e := newEnv(t)
	e.fake.Queue("GET", "/v1/me/tracks", fakespotify.Response{Status: 429, Body: string(fakespotify.Fixture("error_429_quota.json"))})
	res, err := e.s.Run(context.Background(), []string{"library", "playlists"})
	var rl *spotify.RateLimitError
	if !errors.As(err, &rl) || !rl.Quota || rl.Bucket != spotify.BucketLibrary {
		t.Fatalf("err = %v", err)
	}
	if len(res) != 2 || res[0].Status != "error" || res[1].Status != "ok" || syncer.Outcome(res) != "partial" {
		t.Fatalf("results = %+v", res)
	}
	if res[0].Contract.Error == nil || res[0].Contract.Error.Code != "quota_exceeded" || res[0].Contract.Error.Retry == nil {
		t.Fatalf("library error = %+v", res[0].Contract.Error)
	}
	// Held back by the recorded back-off, the step is skipped and the run
	// fails with backed_off, named or not.
	for _, explicit := range []bool{true, false} {
		e.s.Explicit = explicit
		res, err = e.s.Run(context.Background(), []string{"plays", "library"})
		var be *syncer.BackedOffError
		if !errors.As(err, &be) || be.Step != "library" || skipReason(res[0]) != "" || skipReason(res[1]) != "backed_off" {
			t.Fatalf("next run (explicit %v) = %v %+v", explicit, err, res)
		}
		if sk := res[1].Contract.Skip; sk == nil || sk.Backoff == nil || sk.Backoff.Scope != "bucket" || *sk.Backoff.Cause != "quota_exceeded" {
			t.Fatalf("skip = %+v", sk)
		}
	}
	e.s.Explicit = true

	e.fake.Queue("GET", "/v1/me/player/recently-played", fakespotify.Response{Status: 429, Header: map[string]string{"Retry-After": "600"}, Body: `{"error":{"status":429,"message":"API rate limit exceeded"}}`})
	res, err = e.s.Run(context.Background(), []string{"plays", "playlists"})
	if !errors.As(err, &rl) || rl.Quota || len(res) != 2 || skipReason(res[1]) != "stopped_after_rate_limit" || res[1].Skip.StoppedBy != "plays" {
		t.Fatalf("rate limit: err %v, results %+v", err, res)
	}
	if b, ok := backedOff(t, e.db, spotify.BucketTop); !ok || b.Bucket != "" {
		t.Fatalf("a rate limit does not block every bucket: %+v %v", b, ok)
	}
	v, _ := e.db.GetState(context.Background(), "step.library.last_error")
	if v != "quota_exceeded" {
		t.Fatalf("last_error = %s", v)
	}
	if ok, _ := e.db.GetState(context.Background(), "step.library.ok_at"); ok != "" {
		t.Fatal("failed step marked ok")
	}
}

func TestSuccessfulRunClearsRateLimit(t *testing.T) {
	e := newEnv(t)
	e.fake.Queue("GET", "/v1/me/tracks", fakespotify.Response{Status: 429, Body: string(fakespotify.Fixture("error_429_quota.json"))})
	e.s.Run(context.Background(), []string{"library"})
	if _, ok := backedOff(t, e.db, spotify.BucketLibrary); !ok {
		t.Fatal("rate limit not recorded")
	}
	// Later runs skip the library until then; a forced one that gets
	// answers clears it.
	if res, _ := e.s.Run(context.Background(), []string{"library"}); skipReason(res[0]) != "backed_off" {
		t.Fatalf("backed-off step ran: %+v", res[0])
	}
	e.s.Force = true
	e.run(t, "library")
	if _, ok := backedOff(t, e.db, spotify.BucketLibrary); ok {
		t.Fatal("rate limit not cleared after a successful run")
	}
}

// EndBackoffs ends a back-off at the first answer in its scope (any answer,
// /me included, for the app-wide one) but keeps the one the command's own
// 429 recorded, and leaves buckets no request reached.
func TestEndBackoffsFollowsScope(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	record := func(bucket string) {
		t.Helper()
		rl := &spotify.RateLimitError{RetryAfter: time.Hour, Quota: bucket != "", Bucket: bucket}
		if err := syncer.RecordRateLimit(ctx, e.db, rl); err != nil {
			t.Fatal(err)
		}
	}
	record("")
	record(spotify.BucketLibrary)
	if _, err := e.s.API.Me(ctx); err != nil {
		t.Fatal(err)
	}
	if err := syncer.EndBackoffs(ctx, e.db, e.s.API, nil); err != nil {
		t.Fatal(err)
	}
	if _, ok := backedOff(t, e.db, spotify.BucketCatalog); ok {
		t.Fatal("an answered /me did not end the app-wide back-off")
	}
	if _, ok := backedOff(t, e.db, spotify.BucketLibrary); !ok {
		t.Fatal("an answer outside the library bucket ended its back-off")
	}

	// The 429 that ended the command came after its answers: its back-off
	// stays, while the answers end the others.
	if err := e.s.API.Do(ctx, "GET", "/me/tracks", nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	record("")
	quota := &spotify.RateLimitError{Quota: true, Bucket: spotify.BucketLibrary}
	if err := syncer.EndBackoffs(ctx, e.db, e.s.API, fmt.Errorf("sync: %w", quota)); err != nil {
		t.Fatal(err)
	}
	if _, ok := backedOff(t, e.db, spotify.BucketPlays); ok {
		t.Fatal("app-wide back-off survived an answered request")
	}
	if _, ok := backedOff(t, e.db, spotify.BucketLibrary); !ok {
		t.Fatal("the back-off the command recorded was ended")
	}
}

func TestRateLimitIsRemembered(t *testing.T) {
	e := newEnv(t)
	e.fake.Queue("GET", "/v1/me/tracks", fakespotify.Response{Status: 429, Body: string(fakespotify.Fixture("error_429_quota.json"))})
	if _, err := e.s.Run(context.Background(), []string{"library"}); err == nil {
		t.Fatal("expected error")
	}
	b, ok := backedOff(t, e.db, spotify.BucketLibrary)
	if !ok || b.Bucket != spotify.BucketLibrary || b.Until.Before(time.Now().Add(50*time.Minute)) || !strings.Contains(b.Reason, "quota") {
		t.Fatalf("backoff = %+v, %v", b, ok)
	}
	if _, ok := backedOff(t, e.db, spotify.BucketPlays); ok {
		t.Fatal("a library quota error blocks plays")
	}
}

func TestStatusReadsStepResults(t *testing.T) {
	e := newEnv(t)
	e.fake.SavedTracks = []fakespotify.Saved{{ID: fakespotify.TrackKerala, AddedAt: savedAt(1)}}
	e.run(t, "library")
	e.fake.Queue("GET", "/v1/me/player/recently-played", fakespotify.Response{Status: 429, Body: string(fakespotify.Fixture("error_429.json")), Header: map[string]string{"Retry-After": "600"}})
	e.s.Run(context.Background(), []string{"plays"})
	ctx := context.Background()
	st, err := syncer.ReadStepResults(ctx, e.db)
	if err != nil {
		t.Fatal(err)
	}
	lib := st["library"]
	if lib == nil || lib.Status != "ok" || lib.FinishedAt == nil {
		t.Fatalf("library status = %+v", lib)
	}
	if tracks, _ := lib.Counts.(map[string]any)["saved_tracks"].(map[string]any); tracks["total_count"] != float64(1) {
		t.Fatalf("library counts = %v", lib.Counts)
	}
	if p := st["plays"]; p == nil || p.Error == nil || p.Error.Code != "rate_limited" || p.Error.ExitCode != 75 {
		t.Fatalf("plays status = %+v", p)
	}
	if st["top"] != nil {
		t.Fatalf("top never ran: %+v", st["top"])
	}
	if ok, _ := e.db.GetState(ctx, "step.plays.ok_at"); ok != "" {
		t.Fatal("failed step marked ok")
	}
	if ok, _ := e.db.GetState(ctx, "step.library.ok_at"); ok == "" {
		t.Fatal("library not marked ok")
	}
}

// Without Explicit or Full, library and playlists run at most every 12
// hours; plays run every time.
func TestStepsRunWhenDue(t *testing.T) {
	e := newEnv(t)
	e.run(t, "plays", "library", "playlists")
	e.s.Explicit = false
	before := len(e.fake.RequestLog())
	res := e.run(t, "plays", "library", "playlists")
	if skipReason(res[0]) != "" || skipReason(res[1]) != "not_due" || skipReason(res[2]) != "not_due" || syncer.Outcome(res) != "complete" {
		t.Fatalf("results = %+v", res)
	}
	if c := res[1].Contract; c.Skip.Code != nil || c.Skip.DueAt == nil || c.Counts != nil || c.Requests != nil {
		t.Fatalf("not_due skip = %+v", c)
	}
	if got := e.fake.RequestLog()[before:]; len(got) != 1 || !strings.Contains(got[0], "recently-played") {
		t.Fatalf("requests = %v", got)
	}
	// Due again once 12 hours have passed since the last success.
	old := time.Now().Add(-syncer.PlaylistsEvery - time.Minute).UTC().Format(time.RFC3339)
	if _, err := e.db.ExecContext(context.Background(), `UPDATE sync_state SET value = ? WHERE key = 'step.playlists.ok_at'`, old); err != nil {
		t.Fatal(err)
	}
	if res := e.run(t, "library", "playlists"); skipReason(res[0]) != "not_due" || skipReason(res[1]) != "" {
		t.Fatalf("after 12h = %+v", res)
	}
}

// A quota on a step's own bucket fails that step; a later step reading the
// same bucket in the same run is skipped bucket_exhausted_this_run.
func TestQuotaExhaustsItsBucketForTheRun(t *testing.T) {
	e := newEnv(t)
	e.fake.Queue("GET", "/v1/me/tracks", fakespotify.Response{Status: 429, Body: string(fakespotify.Fixture("error_429_quota.json"))})
	res, _ := e.s.Run(context.Background(), []string{"library", "library"})
	if len(res) != 2 || res[0].Status != "error" || skipReason(res[1]) != contract.SkipBucketExhausted {
		t.Fatalf("results = %+v", res)
	}
	sk := res[1].Contract.Skip
	if *sk.Code != contract.QuotaExceeded || sk.Backoff == nil || *sk.Backoff.Bucket != "library" || sk.Backoff.Source != "default" || sk.StoppedBy != nil {
		t.Fatalf("skip = %+v", sk)
	}
}

// The run fails with its first non-ok step's code when every non-ok step
// is retry-class, else with the first one that is not.
func TestRunErrorPrefersFinalFailures(t *testing.T) {
	retry := syncer.StepResult{Step: "plays", Status: "error", Err: errors.New("busy"),
		Contract: contract.SyncStepResult{Error: &contract.EmbeddedError{Code: contract.SpotifyUnavailable}}}
	final := syncer.StepResult{Step: "library", Status: "error", Err: errors.New("denied"),
		Contract: contract.SyncStepResult{Error: &contract.EmbeddedError{Code: contract.Forbidden}}}
	notDue := syncer.StepResult{Step: "top", Status: "skipped", Skip: &syncer.Skip{Reason: contract.SkipNotDue}}
	ok := syncer.StepResult{Step: "playlists", Status: "ok"}
	for _, tc := range []struct {
		results []syncer.StepResult
		want    string
		outcome string
	}{
		{[]syncer.StepResult{ok, notDue}, "<nil>", "complete"},
		{[]syncer.StepResult{retry, ok}, "plays: busy", "partial"},
		{[]syncer.StepResult{retry, final, notDue}, "library: denied", "none"},
	} {
		if got := fmt.Sprint(syncer.RunError(tc.results)); got != tc.want {
			t.Errorf("RunError = %s, want %s", got, tc.want)
		}
		if got := syncer.Outcome(tc.results); got != tc.outcome {
			t.Errorf("Outcome = %s, want %s", got, tc.outcome)
		}
	}
}

// An interrupt stops the run: later steps are skipped stopped_after_error
// with code interrupted.
func TestInterruptStopsTheRun(t *testing.T) {
	e := newEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	e.s.OnStart = func(step string) {
		if step == "library" {
			cancel()
		}
	}
	res, err := e.s.Run(ctx, []string{"plays", "library", "playlists"})
	if err == nil || len(res) != 3 || res[0].Status != "ok" || res[1].Status != "error" {
		t.Fatalf("interrupted run = %v %+v", err, res)
	}
	if sk := res[2].Skip; sk == nil || sk.Reason != contract.SkipStoppedAfterError || sk.Code != contract.Interrupted || sk.StoppedBy != "library" {
		t.Fatalf("after the interrupt = %+v", res[2].Skip)
	}
	if !strings.Contains(err.Error(), "library") || !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
}
