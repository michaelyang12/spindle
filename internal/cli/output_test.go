package cli

import (
	"errors"
	"fmt"
	"testing"

	"github.com/spf13/cobra"

	"github.com/michaelyang12/spindle/internal/spotify"
	"github.com/michaelyang12/spindle/internal/store"
)

// TestWithFixKeepsExitCode wraps every error class in withFix: the wrapper
// adds a fix, but the exit code is the wrapped error's.
func TestWithFixKeepsExitCode(t *testing.T) {
	cmd := &cobra.Command{Use: "spindle"}
	amb := &store.AmbiguousError{Kind: "track", Query: "kerala", Candidates: []store.Candidate{{ID: "track:1", Label: "Kerala"}, {ID: "track:2", Label: "Kerala (Live)"}}}
	cases := []struct {
		name string
		err  error
		code int
	}{
		{"plain", errors.New("disk full"), exitError},
		{"usage", usageError(cmd, errors.New("bad flag")), exitUsage},
		{"unsupported", &cliError{err: errors.New("not on linux"), code: exitUnsupported}, exitUnsupported},
		{"invalid", &store.InvalidError{Msg: "bad energy"}, exitUsage},
		{"vocab", &store.VocabError{Msg: "tag exists"}, exitUsage},
		{"no database", store.ErrNoDatabase, exitNotFound},
		{"not found", &store.NotFoundError{Kind: "playlist", Query: "Sunday Slow"}, exitNotFound},
		{"not found by ID", &store.NotFoundError{Kind: "playlist", Query: "abc", ByID: true}, exitNotFound},
		{"ambiguous", amb, exitNotFound},
		{"unknown tag", &store.UnknownTagError{Tags: []string{"chilll"}}, exitNotFound},
		{"no client ID", spotify.ErrNoClientID, exitAuth},
		{"not logged in", spotify.ErrNotLoggedIn, exitAuth},
		{"reauth", spotify.ErrReauth, exitAuth},
		{"401", &spotify.APIError{Status: 401, Message: "expired"}, exitAuth},
		{"403", &spotify.APIError{Status: 403, Message: "forbidden"}, exitAuth},
		{"rate limit", &spotify.RateLimitError{Message: "slow down"}, exitRateLimit},
	}
	for _, c := range cases {
		for _, wrapped := range []error{c.err, fmt.Errorf("context: %w", c.err)} {
			if got := explain(wrapped, "spindle x").Code; got != c.code {
				t.Fatalf("%s: unwrapped exit %d, want %d (test table is wrong)", c.name, got, c.code)
			}
			e := explain(withFix(wrapped, "spindle wrapper-fix", "wrapper note"), "spindle x")
			if e.Code != c.code {
				t.Errorf("%s: withFix exit %d, want %d", c.name, e.Code, c.code)
			}
			if e.Error != wrapped.Error() {
				t.Errorf("%s: error %q, want %q", c.name, e.Error, wrapped.Error())
			}
			if e.Fix == "" {
				t.Errorf("%s: no fix", c.name)
			}
			outer := explain(fmt.Errorf("outer: %w", withFix(wrapped, "spindle wrapper-fix", "")), "spindle x")
			if outer.Code != c.code || outer.Error != "outer: "+wrapped.Error() {
				t.Errorf("%s: wrapped withFix = exit %d %q", c.name, outer.Code, outer.Error)
			}
		}
	}

	// An unclassified error takes the wrapper's fix and note.
	e := explain(withFix(errors.New("disk full"), "spindle wrapper-fix", "wrapper note"), "spindle x")
	if e.Fix != "spindle wrapper-fix" || e.Note != "wrapper note" {
		t.Errorf("plain: fix %q note %q", e.Fix, e.Note)
	}
	// A known class keeps its candidates and its own, more specific fix.
	e = explain(withFix(amb, "spindle wrapper-fix", ""), "spindle show track")
	if len(e.Candidates) != 2 || e.Fix != "spindle show track <one of the candidate IDs>" {
		t.Errorf("ambiguous: %+v", e)
	}
	// The wrapper's note fills in when the class has none.
	e = explain(withFix(spotify.ErrReauth, "spindle auth login", "check the redirect URI"), "spindle auth login")
	if e.Fix != "spindle auth login" || e.Note != "check the redirect URI" {
		t.Errorf("reauth: fix %q note %q", e.Fix, e.Note)
	}
}
