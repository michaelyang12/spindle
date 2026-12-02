package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"text/tabwriter"
	"time"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"github.com/michaelyang12/spindle/internal/lastfm"
	"github.com/michaelyang12/spindle/internal/spotify"
	"github.com/michaelyang12/spindle/internal/store"
)

const defaultLimit = 20

const narrowHint = "Narrow the search, or pass --limit N (0 for all)."

func addLimitFlag(cmd *cobra.Command, p *int) {
	cmd.Flags().IntVar(p, "limit", defaultLimit, "maximum rows to show (0 for all)")
}

// writeJSON prints one compact JSON document per command.
func (a *app) writeJSON(v any) error {
	return writeJSONTo(a.stdout, v)
}

func writeJSONTo(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	return enc.Encode(v)
}

// printList prints rows as a table, or the list envelope as JSON. total is
// how many rows exist before limiting; when more exist than are shown, the
// hint says how to narrow the search.
func printList[T any](a *app, cols []string, rows [][]string, items []T, total int, hint string) error {
	if hint == "" {
		hint = narrowHint
	}
	if a.jsonOut {
		return a.writeJSON(store.NewList(items, total, hint))
	}
	a.printRows(cols, rows, total, hint)
	return nil
}

// printRows prints a table and, when rows were cut, the narrowing footer.
func (a *app) printRows(cols []string, rows [][]string, total int, hint string) {
	if len(rows) == 0 {
		fmt.Fprintln(a.stdout, "(no results)")
		return
	}
	a.printTable(cols, rows)
	if total > len(rows) {
		fmt.Fprintf(a.stdout, "-- %d of %d shown. %s\n", len(rows), total, hint)
	}
}

// printTable prints aligned columns. Long names are clipped, but never a
// column whose header ends in ID or URI (those get copied verbatim) or the
// COUNTS column.
func (a *app) printTable(cols []string, rows [][]string) {
	tw := tabwriter.NewWriter(a.stdout, 0, 0, 2, ' ', 0)
	if len(cols) > 0 {
		fmt.Fprintln(tw, strings.Join(cols, "\t"))
	}
	for _, r := range rows {
		cells := make([]string, len(r))
		for i, c := range r {
			if i < len(cols) && (strings.HasSuffix(cols[i], "ID") || strings.HasSuffix(cols[i], "URI") || cols[i] == "COUNTS") {
				cells[i] = oneLine(c)
			} else {
				cells[i] = clip(c, 48)
			}
		}
		fmt.Fprintln(tw, strings.Join(cells, "\t"))
	}
	tw.Flush()
}

// printFields prints label/value pairs, skipping empty values.
func (a *app) printFields(pairs ...string) {
	tw := tabwriter.NewWriter(a.stdout, 0, 0, 2, ' ', 0)
	for i := 0; i+1 < len(pairs); i += 2 {
		if pairs[i+1] == "" {
			continue
		}
		fmt.Fprintf(tw, "%s\t%s\n", pairs[i], oneLine(pairs[i+1]))
	}
	tw.Flush()
}

func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func clip(s string, n int) string {
	s = oneLine(s)
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n-3]) + "..."
}

func duration(ms int) string {
	d := time.Duration(ms) * time.Millisecond
	return fmt.Sprintf("%d:%02d", int(d.Minutes()), int(d.Seconds())%60)
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

// Exit codes, so a caller can tell what kind of action a failure needs.
const (
	exitError       = 1  // anything else
	exitUsage       = 2  // bad arguments or flags; see --help
	exitNotFound    = 3  // nothing (or more than one thing) matched
	exitAuth        = 4  // configuration or login needed, or account not allowed
	exitUnsupported = 69 // not available on this platform (EX_UNAVAILABLE)
	exitRateLimit   = 75 // Spotify asked us to wait (EX_TEMPFAIL)
)

// cliError attaches the command that resolves an error, an optional note
// explaining it, and the exit code.
type cliError struct {
	err  error
	fix  string
	note string
	code int
}

func (e *cliError) Error() string { return e.err.Error() }
func (e *cliError) Unwrap() error { return e.err }

func withFix(err error, fix, note string) error {
	if err == nil {
		return nil
	}
	return &cliError{err: err, fix: fix, note: note}
}

// usageError marks a bad invocation; the fix is the command's help.
func usageError(cmd *cobra.Command, err error) error {
	return &cliError{err: err, fix: cmd.CommandPath() + " --help", code: exitUsage}
}

// problem is one bad argument, stdin line, JSON line or plan op of a batch.
type problem struct {
	Where string `json:"where"`
	Error string `json:"error"`
	Fix   string `json:"fix,omitempty"`
	// Candidates have type-prefixed IDs ("track:2V5V...").
	Candidates []store.Candidate `json:"candidates,omitempty"`
	// Suggestions maps each unknown tag to the closest vocabulary tags.
	Suggestions map[string][]string `json:"suggestions,omitempty"`
}

// newProblem describes err at where, keeping ambiguous candidates and tag
// suggestions structured.
func newProblem(where string, err error) problem {
	p := problem{Where: where, Error: err.Error()}
	var amb *store.AmbiguousError
	var ut *store.UnknownTagError
	var ce *cliError
	if errors.As(err, &ce) && ce.code != exitUsage {
		p.Fix = ce.fix
	}
	if errors.As(err, &amb) {
		for _, c := range amb.Candidates {
			p.Candidates = append(p.Candidates, store.Candidate{ID: amb.Kind + ":" + c.ID, Label: c.Label})
		}
	}
	if errors.As(err, &ut) {
		p.Suggestions = ut.Suggestions
	}
	return p
}

// batchError reports every bad item of a batch at once.
type batchError struct {
	msg      string
	problems []problem
	fix      string
	note     string
	code     int
}

func (e *batchError) Error() string {
	var b strings.Builder
	b.WriteString(e.msg)
	for _, p := range e.problems {
		b.WriteString("\n  " + p.Where + ": " + p.Error)
	}
	return b.String()
}

type errorJSON struct {
	Error      string            `json:"error"`
	Fix        string            `json:"fix,omitempty"`
	Note       string            `json:"note,omitempty"`
	Candidates []store.Candidate `json:"candidates,omitempty"`
	// Suggestions maps each unknown tag to the closest vocabulary tags.
	Suggestions map[string][]string `json:"suggestions,omitempty"`
	// Problems lists every bad item when a batch was refused.
	Problems []problem `json:"problems,omitempty"`
	Code     int       `json:"exit_code"`
}

// explain maps an error to the command that fixes it, a note, candidates to
// choose from, and an exit code. cmdPath is the failing command, e.g.
// "spindle show track".
func explain(err error, cmdPath string) errorJSON {
	out := errorJSON{Error: err.Error(), Code: exitError}
	var ce *cliError
	var amb *store.AmbiguousError
	var unknownTag *store.UnknownTagError
	var vocabErr *store.VocabError
	var invalid *store.InvalidError
	var nf *store.NotFoundError
	var rl *spotify.RateLimitError
	var ae *spotify.APIError
	var lrl *lastfm.RateLimitError
	var be *batchError
	switch {
	case errors.As(err, &be):
		out.Error, out.Problems, out.Fix, out.Note, out.Code = be.msg, be.problems, be.fix, be.note, be.code
	case errors.As(err, &ce):
		out.Fix, out.Note = ce.fix, ce.note
		if ce.code != 0 {
			out.Code = ce.code
		}
		if errors.As(ce.err, &rl) {
			out.Code = exitRateLimit
		}
		if errors.As(ce.err, &amb) {
			out.Candidates = amb.Candidates
		}
	case errors.Is(err, spotify.ErrNoClientID):
		out.Fix = "spindle config set client_id <client ID of your Spotify app>"
		out.Note = "create an app at https://developer.spotify.com/dashboard (Web API, redirect URI http://127.0.0.1:8765/callback); guide: https://github.com/michaelyang12/spindle#setup"
		out.Code = exitAuth
	case errors.Is(err, spotify.ErrNotLoggedIn), errors.Is(err, spotify.ErrReauth),
		errors.As(err, &ae) && ae.Status == 401:
		out.Fix = "spindle auth login"
		out.Code = exitAuth
	case errors.Is(err, store.ErrNoDatabase):
		out.Fix = "spindle sync"
		out.Code = exitNotFound
	case errors.As(err, &unknownTag):
		u := unknownTag.Tags[0]
		out.Suggestions = unknownTag.Suggestions
		var hints []string
		for _, t := range unknownTag.Tags {
			if sug := unknownTag.Suggestions[t]; len(sug) > 0 {
				hints = append(hints, fmt.Sprintf("%s: did you mean %s?", t, strings.Join(sug, ", ")))
			}
		}
		add := "spindle vocab add " + shellQuote(u) + " --kind <mood|energy|context|genre>"
		alias := "spindle vocab alias " + shellQuote(u) + " <tag>"
		switch {
		case len(hints) > 0:
			out.Fix = "spindle vocab ls"
			out.Note = strings.Join(hints, " ") + " Otherwise map the word to a tag (" + alias + "), or add it if the user agrees the vocabulary needs it (" + add + ")."
		case strings.HasPrefix(cmdPath, "spindle tag ls"):
			out.Fix = "spindle vocab ls"
			out.Note = "no close tag; list the vocabulary"
		default:
			out.Fix = add
			out.Note = "the vocabulary is in spindle vocab ls; to map the word to an existing tag instead: " + alias + ". Add tags only when the user agrees the vocabulary needs them."
		}
		out.Code = exitNotFound
	case errors.As(err, &invalid):
		out.Fix = cmdPath + " --help"
		out.Code = exitUsage
	case errors.As(err, &vocabErr):
		out.Fix = vocabErr.Fix
		if out.Fix == "" {
			out.Fix = "spindle vocab ls"
		}
		out.Code = exitUsage
	case errors.As(err, &amb):
		out.Candidates = amb.Candidates
		out.Fix = cmdPath + " <one of the candidate IDs>"
		out.Code = exitNotFound
	case errors.As(err, &nf) && nf.ByID:
		out.Fix = "spindle sync"
		out.Note = "that ID is not stored locally: only your library, your own playlists, plays and top items are; sync if it is new"
		out.Code = exitNotFound
	case errors.As(err, &nf):
		out.Fix = "spindle find " + shellQuote(strings.Join(strings.Fields(strings.ReplaceAll(nf.Query, " - ", " ")), " "))
		out.Note = "only your library, your own playlists, plays and top items are stored; run spindle sync if it is new"
		out.Code = exitNotFound
	case errors.As(err, &rl):
		out.Fix = "spindle sync status"
		if cmdPath == "spindle sync" {
			out.Fix = "spindle sync"
		}
		out.Note = rateLimitNote(rl)
		out.Code = exitRateLimit
	case errors.Is(err, lastfm.ErrNoKey), errors.Is(err, lastfm.ErrBadKey):
		out.Fix = "spindle config set lastfm_api_key <key>"
		out.Note = "get a free API key at https://www.last.fm/api/account/create"
		out.Code = exitAuth
	case errors.As(err, &lrl):
		out.Fix = cmdPath
		out.Note = "Last.fm is refusing requests for now; rerun in a few minutes (cached results cost nothing)"
		out.Code = exitRateLimit
	case lastfm.IsUnavailable(err):
		out.Fix = cmdPath
		out.Note = "Last.fm is not answering properly; rerun later"
		out.Code = exitRateLimit
	case errors.As(err, &ae) && ae.Status == 403:
		out.Fix = "spindle auth status"
		out.Note = "Spotify refused access: in development mode your account must be listed under User Management in the app's dashboard, and the app owner needs Premium; missing scopes also cause this"
		out.Code = exitAuth
	}
	return out
}

func rateLimitNote(rl *spotify.RateLimitError) string {
	what := "Spotify rate limit hit"
	if rl.Quota {
		what = "the Spotify developer account's quota is used up"
	}
	if rl.RetryAfter > 0 {
		return fmt.Sprintf("%s; rerun after %s", what, time.Now().Add(rl.RetryAfter).Format("2006-01-02 15:04"))
	}
	if rl.Quota {
		return what + "; wait a few hours before rerunning"
	}
	return what + "; wait a minute before rerunning"
}

func (a *app) printError(err error, cmdPath string) int {
	e := explain(err, cmdPath)
	if a.jsonOut {
		enc := json.NewEncoder(a.stderr)
		enc.SetEscapeHTML(false)
		enc.Encode(e)
		return e.Code
	}
	line := func(format string, args ...any) {
		for _, l := range strings.Split(fmt.Sprintf(format, args...), "\n") {
			fmt.Fprintf(a.stderr, "%s%s\n", a.logStamp, l)
		}
	}
	line("error: %s", e.Error)
	for _, c := range e.Candidates {
		line("  %s  %s", c.ID, c.Label)
	}
	for _, p := range e.Problems {
		line("  %s: %s", p.Where, p.Error)
		for _, c := range p.Candidates {
			line("      %s  %s", c.ID, c.Label)
		}
		for _, t := range slices.Sorted(maps.Keys(p.Suggestions)) {
			if sug := p.Suggestions[t]; len(sug) > 0 {
				line("      %s: did you mean %s?", t, strings.Join(sug, ", "))
			}
		}
		if p.Fix != "" {
			line("      fix: %s", p.Fix)
		}
	}
	if e.Note != "" {
		line("note: %s", e.Note)
	}
	if e.Fix != "" {
		line("fix: %s", e.Fix)
	}
	return e.Code
}

// shellQuote quotes s for a POSIX shell when it contains anything beyond
// plain word characters.
func shellQuote(s string) string { return store.ShellQuote(s) }
