package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/michaelyang12/spindle/internal/config"
	"github.com/michaelyang12/spindle/internal/contract"
	"github.com/michaelyang12/spindle/internal/fsutil"
	"github.com/michaelyang12/spindle/internal/plan"
	"github.com/michaelyang12/spindle/internal/spotify"
	"github.com/michaelyang12/spindle/internal/store"
	"github.com/michaelyang12/spindle/internal/syncer"
	"github.com/michaelyang12/spindle/schemas/schematest"
)

// TestClassificationSurvivesWrapping wraps every error class: a wrapper
// that adds a fix (withFix) or context (%w) never changes the code, and
// every resulting error document is valid against the error schema
// (docs/contract/errors.md#classification).
func TestClassificationSurvivesWrapping(t *testing.T) {
	cmd := &cobra.Command{Use: "spindle"}
	amb := &store.AmbiguousError{Kind: "track", Query: "kerala", Candidates: []store.Candidate{{ID: "a", Label: "Kerala"}, {ID: "b", Label: "Kerala (Live)"}},
		Match: store.EmptyMatch("track", "kerala", false)}
	amb.Match.Status = "ambiguous"
	until := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name string
		err  error
		code contract.Code
	}{
		{"plain", errors.New("disk full"), contract.Internal},
		{"usage", usageError(cmd, errors.New("bad flag")), contract.Usage},
		{"unsupported", &cliError{err: errors.New("not on linux"), code: contract.UnsupportedPlatform}, contract.UnsupportedPlatform},
		{"invalid", &store.InvalidError{Msg: "bad energy"}, contract.InvalidValue},
		{"vocab", &store.VocabError{Msg: "tag exists"}, contract.Conflict},
		{"vocab unknown", &store.VocabError{Msg: "not a tag", Unknown: true}, contract.UnknownTag},
		{"no database", store.ErrNoDatabase, contract.NoDatabase},
		{"schema newer", &store.SchemaNewerError{DB: 12, Supported: 10}, contract.DBSchemaNewer},
		{"not found", &store.NotFoundError{Kind: "playlist", Query: "Sunday Slow"}, contract.NotFound},
		{"not found by ID", &store.NotFoundError{Kind: "playlist", Query: "abc", ByID: true}, contract.NotFound},
		{"ambiguous", amb, contract.Ambiguous},
		{"unknown tag", &store.UnknownTagError{Tags: []string{"chilll"}, Suggestions: map[string][]string{"chilll": {"calm"}}}, contract.UnknownTag},
		{"no client ID", spotify.ErrNoClientID, contract.ConfigMissing},
		{"config file", &config.InvalidError{Source: "file", Name: "/x/config.json", Err: errors.New("bad")}, contract.ConfigInvalid},
		{"config env", &config.InvalidError{Source: "env", Name: "SPINDLE_X", Value: "y", Err: errors.New("bad")}, contract.ConfigInvalid},
		{"not logged in", spotify.ErrNotLoggedIn, contract.AuthRequired},
		{"reauth", spotify.ErrReauth, contract.AuthRequired},
		{"401", &spotify.APIError{Status: 401, Message: "expired"}, contract.AuthRequired},
		{"403", &spotify.APIError{Status: 403, Message: "forbidden"}, contract.Forbidden},
		{"503", &spotify.APIError{Status: 503, Message: "down"}, contract.SpotifyUnavailable},
		{"rate limit", &spotify.RateLimitError{Message: "slow down"}, contract.RateLimited},
		{"quota", &spotify.RateLimitError{Quota: true, Bucket: "library", RetryAfter: time.Hour}, contract.QuotaExceeded},
		{"backed off", &syncer.BackedOffError{Step: "library", Backoff: syncer.Backoff{Bucket: "library", Until: until, Reason: "quota exceeded"}}, contract.BackedOff},
		{"backed off plan", plan.ErrBackedOff, contract.BackedOff},
		{"stale read", plan.ErrStaleRead, contract.StaleRead},
		{"locked", fmt.Errorf("sync lock: %w", fsutil.ErrLocked), contract.Locked},
		{"lock unsupported", fsutil.ErrUnsupported, contract.UnsupportedPlatform},
		{"state", &plan.StateError{Code: "not_checked", Msg: "not checked", Fix: "spindle plan check x.json"}, contract.NotChecked},
		{"state cause", &plan.StateError{Code: "stale_read", Msg: "still old", Err: plan.ErrStaleRead}, contract.StaleRead},
		{"apply stopped", &plan.ApplyError{PlanID: 3, Done: 1, Total: 2, Err: &spotify.RateLimitError{}}, contract.RateLimited},
		{"invalid plan", &plan.InvalidPlanError{Problems: []plan.Problem{{Code: "invalid_value", Severity: "error", Message: "y", Pointer: ptr("/ops/0")}, {Code: "not_managed", Severity: "error", Message: "x", Pointer: ptr("/ops/1/playlist")}}}, contract.InvalidValue},
	}
	a := &app{argv: []string{"sync"}, now: func() time.Time { return until }}
	for _, c := range cases {
		for _, wrapped := range []error{c.err, fmt.Errorf("context: %w", c.err)} {
			for _, e := range []error{wrapped, withFix(wrapped, "spindle wrapper-fix", "wrapper note"), fmt.Errorf("outer: %w", withFix(wrapped, "spindle wrapper-fix", ""))} {
				got := a.classify(e)
				if got.Code != c.code {
					t.Errorf("%s: %v classified %s, want %s", c.name, e, got.Code, c.code)
				}
				if got.ExitCode != c.code.ExitCode() {
					t.Errorf("%s: exit %d, want %d", c.name, got.ExitCode, c.code.ExitCode())
				}
				if got.Message != e.Error() && len(got.Problems) == 0 {
					t.Errorf("%s: message %q, want %q", c.name, got.Message, e.Error())
				}
				var buf bytes.Buffer
				a.stderr, a.jsonOut = &buf, true
				a.printError(e, nil)
				if err := schematest.Validate("error", buf.Bytes()); err != nil {
					t.Errorf("%s: %v\n%s", c.name, err, buf.String())
				}
			}
		}
	}

	// The wrapper's fix is kept as an action after the class's own.
	got := a.classify(withFix(spotify.ErrReauth, "spindle wrapper-fix", "check the redirect URI"))
	if len(got.Actions) != 2 || actionText(got.Actions[0]) != "spindle auth login" || got.Actions[0].Kind != "user_only" ||
		actionText(got.Actions[1]) != "spindle wrapper-fix" {
		t.Errorf("reauth actions: %+v", got.Actions)
	}
	// A refused plan takes the code of its most severe problem: usage (2)
	// before conflict (5).
	if got := a.classify(&plan.InvalidPlanError{Problems: []plan.Problem{{Code: "not_managed", Severity: "error", Pointer: ptr("/ops/0/playlist")}, {Code: "duplicate_track", Severity: "error", Pointer: ptr("/ops/1/tracks/1")}}}); got.Code != contract.DuplicateTrack {
		t.Errorf("plan severity: %s", got.Code)
	}
	// A retry-class error leads with the retry of the same command, and a
	// back-off offers the override that ignores it.
	got = a.classify(&syncer.BackedOffError{Step: "library", Backoff: syncer.Backoff{Until: until, Reason: "rate limited"}})
	if got.Retry == nil || got.Retry.NotBefore != "2026-12-03T12:00:00.000Z" || got.Retry.Source != "recorded" || len(got.Actions) < 2 ||
		got.Actions[0].Kind != "retry" || actionText(got.Actions[1]) != "spindle sync --force" || !got.Actions[1].RequiresConfirmation {
		data, _ := json.Marshal(got)
		t.Errorf("backed off: %s", data)
	}
}

func TestSplitCommand(t *testing.T) {
	for in, want := range map[string][]string{
		`spindle find kerala`:                           {"spindle", "find", "kerala"},
		`spindle resolve "<artist> - <title>"`:          {"spindle", "resolve", "<artist> - <title>"},
		`spindle vocab alias 'lo fi' <tag>`:             {"spindle", "vocab", "alias", "lo fi", "<tag>"},
		`spindle plan apply 'a b.json' --resend-create`: {"spindle", "plan", "apply", "a b.json", "--resend-create"},
	} {
		got, ok := splitCommand(in)
		if !ok || fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("splitCommand(%q) = %q", in, got)
		}
	}
	acts := fixActionsStatic(`spindle resolve "<artist> - <title>"`, "")
	if len(acts) != 1 || acts[0].Kind != "rerun_with" || acts[0].Argv[2] != "{artist_title}" || actionText(acts[0]) != "spindle resolve <artist> - <title>" {
		t.Errorf("placeholder action: %+v", acts)
	}
	acts = fixActionsStatic(`crontab -l | grep -vF x | crontab -`, "remove the line")
	if len(acts) != 1 || acts[0].Kind != "external" || acts[0].Argv != nil || *acts[0].Shell != "crontab -l | grep -vF x | crontab -" {
		t.Errorf("shell action: %+v", acts)
	}
}

func ptr(s string) *string { return &s }
