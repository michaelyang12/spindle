package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"text/tabwriter"
	"time"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"github.com/michaelyang12/spindle/internal/spotify"
	"github.com/michaelyang12/spindle/internal/store"
)

const defaultLimit = 20

const narrowHint = "Narrow the search, or pass --limit N (0 for all)."

func addLimitFlag(cmd *cobra.Command, p *int) {
	cmd.Flags().IntVar(p, "limit", defaultLimit, "maximum rows to show (0 for all)")
}

func (a *app) writeJSON(v any) error {
	enc := json.NewEncoder(a.stdout)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	return enc.Encode(v)
}

// listJSON is the JSON shape of every list command.
type listJSON struct {
	Items any    `json:"items"`
	Total int    `json:"total"`
	Shown int    `json:"shown"`
	Hint  string `json:"hint,omitempty"`
}

// printList prints rows as a table (or items as JSON). total is the number of
// rows that exist before limiting; when more exist than shown, a hint says
// how to narrow the search.
func (a *app) printList(cols []string, rows [][]string, items any, total int, hint string) error {
	if hint == "" {
		hint = narrowHint
	}
	if a.jsonOut {
		out := listJSON{Items: items, Total: total, Shown: len(rows)}
		if total > len(rows) {
			out.Hint = hint
		}
		return a.writeJSON(out)
	}
	if len(rows) == 0 {
		fmt.Fprintln(a.stdout, "(no results)")
		return nil
	}
	a.printTable(cols, rows)
	if total > len(rows) {
		fmt.Fprintf(a.stdout, "-- %d of %d shown. %s\n", len(rows), total, hint)
	}
	return nil
}

func (a *app) printTable(cols []string, rows [][]string) {
	tw := tabwriter.NewWriter(a.stdout, 0, 0, 2, ' ', 0)
	if len(cols) > 0 {
		fmt.Fprintln(tw, strings.Join(cols, "\t"))
	}
	for _, r := range rows {
		cells := make([]string, len(r))
		for i, c := range r {
			cells[i] = clip(c, 48)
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

func limitRows[T any](items []T, limit int) []T {
	if limit > 0 && len(items) > limit {
		return items[:limit]
	}
	return items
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

// fixError attaches the command that resolves an error.
type fixError struct {
	err error
	fix string
}

func (e *fixError) Error() string { return e.err.Error() }
func (e *fixError) Unwrap() error { return e.err }

func withFix(err error, fix string) error {
	if err == nil {
		return nil
	}
	return &fixError{err: err, fix: fix}
}

// usageError is a bad invocation; the fix is the command's help.
func usageError(cmd *cobra.Command, format string, args ...any) error {
	return withFix(fmt.Errorf(format, args...), cmd.CommandPath()+" --help")
}

type errorJSON struct {
	Error      string            `json:"error"`
	Fix        string            `json:"fix,omitempty"`
	Candidates []store.Candidate `json:"candidates,omitempty"`
}

// explain maps an error to its fix command and any candidates to choose from.
// cmdPath is the failing command, e.g. "spindle show track".
func explain(err error, cmdPath string) errorJSON {
	out := errorJSON{Error: err.Error()}
	var fe *fixError
	var amb *store.AmbiguousError
	var nf *store.NotFoundError
	var rl *spotify.RateLimitError
	var ae *spotify.APIError
	switch {
	case errors.As(err, &fe):
		out.Fix = fe.fix
	case errors.Is(err, spotify.ErrNoClientID):
		out.Fix = "spindle config set client_id <client ID of your Spotify app>"
	case errors.Is(err, spotify.ErrNotLoggedIn), errors.Is(err, spotify.ErrReauth):
		out.Fix = "spindle auth login"
	case errors.Is(err, store.ErrNoDatabase):
		out.Fix = "spindle sync"
	case errors.As(err, &amb):
		out.Candidates = amb.Candidates
		out.Fix = fmt.Sprintf("%s <one of the IDs above>", cmdPath)
	case errors.As(err, &nf):
		out.Fix = "spindle sync   (if it was added since the last sync)"
	case errors.As(err, &rl):
		out.Fix = "wait " + rl.RetryAfter.Round(time.Second).String() + ", then rerun; see spindle sync status"
		if rl.RetryAfter == 0 {
			out.Fix = "wait a while, then rerun; see spindle sync status"
		}
	case errors.As(err, &ae) && ae.Status == 403:
		out.Fix = "spindle auth login   (to grant missing scopes)"
	}
	return out
}

func (a *app) printError(err error, cmdPath string) {
	e := explain(err, cmdPath)
	if a.jsonOut {
		enc := json.NewEncoder(a.stderr)
		enc.SetEscapeHTML(false)
		enc.Encode(e)
		return
	}
	fmt.Fprintf(a.stderr, "error: %s\n", e.Error)
	for _, c := range e.Candidates {
		fmt.Fprintf(a.stderr, "  %s  %s\n", c.ID, c.Label)
	}
	if e.Fix != "" {
		fmt.Fprintf(a.stderr, "fix: %s\n", e.Fix)
	}
}

func shellQuote(s string) string {
	if s != "" && !strings.ContainsAny(s, " \t\n'\"\\$`!*?&;|<>()[]{}#~") {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
