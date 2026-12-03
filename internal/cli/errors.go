package cli

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/michaelyang12/spindle/internal/config"
	"github.com/michaelyang12/spindle/internal/contract"
	"github.com/michaelyang12/spindle/internal/fsutil"
	"github.com/michaelyang12/spindle/internal/plan"
	"github.com/michaelyang12/spindle/internal/spotify"
	"github.com/michaelyang12/spindle/internal/store"
	"github.com/michaelyang12/spindle/internal/syncer"
)

// Exit codes, kept as names for the tests; contract.Code decides them.
const (
	exitError       = contract.ExitInternal
	exitUsage       = contract.ExitUsage
	exitNotFound    = contract.ExitNotFound
	exitAuth        = contract.ExitAuthConfig
	exitConflict    = contract.ExitConflict
	exitVersion     = contract.ExitVersionSkew
	exitUnsupported = contract.ExitUnsupported
	exitRateLimit   = contract.ExitRetryLater
	exitInterrupted = contract.ExitInterrupted
)

// pollWait is how far ahead not_before is set for a retry whose wait
// spindle cannot know (a lock, a busy database, a stale read).
const pollWait = time.Minute

// cliError is an error with what the contract needs to report it. A zero
// code means "classify err"; the wrapper then only adds its fix.
type cliError struct {
	err     error
	code    contract.Code
	fix     string // a command line, reported as an action
	note    string // what the fix does, or why it is needed
	details map[string]any
	actions []contract.Action
	retry   *contract.Retry
}

func (e *cliError) Error() string { return e.err.Error() }

func (e *cliError) Unwrap() error { return e.err }

// withFix decorates err with the command that resolves it.
func withFix(err error, fix, note string) error {
	if err == nil {
		return nil
	}
	return &cliError{err: err, fix: fix, note: note}
}

// usageError marks a bad invocation; the fix is the command's help.
func usageError(cmd *cobra.Command, err error) error {
	return &cliError{err: err, code: contract.Usage, fix: cmd.CommandPath() + " --help"}
}

// inputError reports an input file or stdin that cannot be read.
func inputError(path string, err error) error {
	reason := "unreadable"
	switch {
	case errors.Is(err, fs.ErrNotExist):
		reason = "not_found"
	case strings.Contains(err.Error(), "is a directory"):
		reason = "is_directory"
	}
	var p any
	if path != "" && path != "-" {
		if abs, aerr := filepath.Abs(path); aerr == nil {
			p = abs
		}
	}
	return &cliError{err: err, code: contract.InvalidInput, details: map[string]any{"path": p, "reason": reason}}
}

// problem is one bad item of a batch: an argument, a stdin or file line,
// or a plan op.
type problem struct {
	loc  *contract.Location
	err  error
	code contract.Code // "" classifies err
	// ready is a problem built in full, reported as is (loc, err and code
	// are unused).
	ready *contract.Problem
}

func newProblem(loc *contract.Location, err error) problem { return problem{loc: loc, err: err} }

// relabeled gives an error a clearer message while keeping it classifiable.
type relabeled struct {
	msg string
	err error
}

func (e *relabeled) Error() string { return e.msg }

func (e *relabeled) Unwrap() error { return e.err }

func relabel(msg string, err error) error { return &relabeled{msg: msg, err: err} }

// backedOff refuses to call Spotify while a recorded back-off is in force.
// fix, if set, is the command that ignores it.
func backedOff(b syncer.Backoff, fix string) error {
	return &cliError{err: fmt.Errorf("not calling Spotify until %s (%s)", b.Until.Local().Format("2006-01-02 15:04"), b.Reason),
		code: contract.BackedOff, retry: backoffRetry(b), fix: fix, note: "ignore the back-off; may spend more quota"}
}

// lockedError reports the sync lock held by another process.
func lockedError(msg string) error {
	return &cliError{err: errors.New(msg), code: contract.Locked, details: map[string]any{"lock": "sync", "holder": nil}}
}

// batchError reports every bad item of a batch at once. Its code is that of
// its first problem in severity order (errors.md#refused-batches).
type batchError struct {
	msg      string
	problems []problem
	fix      string
	note     string
}

func (e *batchError) Error() string {
	var b strings.Builder
	b.WriteString(e.msg)
	for _, p := range e.problems {
		if p.ready != nil {
			b.WriteString("\n  " + locationText(p.ready.Location) + ": " + p.ready.Message)
			continue
		}
		b.WriteString("\n  " + locationText(p.loc) + ": " + p.err.Error())
	}
	return b.String()
}

// severity orders exit classes for a refused batch: usage first, then
// auth, conflict, not found, retry.
var severity = map[int]int{exitUsage: 0, exitAuth: 1, exitConflict: 2, exitNotFound: 3, exitRateLimit: 4}

// classify turns any error into the contract's error object.
func (a *app) classify(err error) contract.Error {
	out := contract.Error{Code: contract.Internal, Message: err.Error(), Details: map[string]any{},
		Problems: []contract.Problem{}, Actions: []contract.Action{}}
	var ce *cliError
	var be *batchError
	switch {
	case errors.As(err, &be):
		out.Message = be.msg
		for _, p := range be.problems {
			out.Problems = append(out.Problems, a.problemOf(p))
		}
		takeFirstProblem(&out)
		out.Actions = append(out.Actions, a.fixActions(be.fix, be.note)...)
	case errors.As(err, &ce) && ce.code == "":
		inner := a.classify(ce.err)
		inner.Message = out.Message
		inner.Actions = append(inner.Actions, a.fixActions(ce.fix, ce.note)...)
		out = inner
	case errors.As(err, &ce):
		inner := a.classifyKnown(ce.err, out)
		out.Code, out.Details, out.Retry = ce.code, inner.Details, ce.retry
		if out.Retry == nil && inner.Code == ce.code {
			out.Retry = inner.Retry
		}
		for k, v := range ce.details {
			out.Details[k] = v
		}
		out.Actions = append(append(out.Actions, ce.actions...), a.fixActions(ce.fix, ce.note)...)
	default:
		out = a.classifyKnown(err, out)
	}
	out.ExitCode = out.Code.ExitCode()
	if (out.Code == contract.NotFound || out.Code == contract.Ambiguous) && len(out.Problems) == 0 && out.Match == nil {
		out.Match = store.EmptyMatch("", "", false)
	}
	if out.ExitCode == exitRateLimit {
		if out.Retry == nil {
			cause := out.Code
			if cause == contract.BackedOff {
				cause = contract.RateLimited
			}
			out.Retry = contract.NewRetry(a.clock().Add(pollWait), 0, "", cause, "heuristic")
		}
		out.Actions = append(a.retryActions(out), out.Actions...)
	}
	out.Actions = dedupeActions(out.Actions)
	return out
}

// classifyKnown maps the error types spindle's packages return.
func (a *app) classifyKnown(err error, out contract.Error) contract.Error {
	var (
		rl      *spotify.RateLimitError
		ae      *spotify.APIError
		bo      *syncer.BackedOffError
		km      *store.KindMismatchError
		amb     *store.AmbiguousError
		nf      *store.NotFoundError
		ut      *store.UnknownTagError
		ve      *store.VocabError
		inv     *store.InvalidError
		newer   *store.SchemaNewerError
		older   *store.MigrationRequiredError
		se      *plan.StateError
		ip      *plan.InvalidPlanError
		ape     *plan.ApplyError
		cfg     *config.InvalidError
		urlErr  *url.Error
		netErr  net.Error
		details = out.Details
	)
	set := func(code contract.Code, fix, note string) {
		out.Code = code
		out.Actions = append(out.Actions, a.fixActions(fix, note)...)
	}
	switch {
	case errors.As(err, &ape):
		out = a.classifyKnown(ape.Err, out)
		out.Message = err.Error()
		// Progress, the playlists and unsure are in error.partial.
		details["apply_id"] = ape.PlanID
		out.Actions = append(out.Actions, a.fixActions(fmt.Sprintf("spindle undo --apply %d -o <undo.json>", ape.PlanID),
			"roll the playlists back instead of resuming")...)
	case errors.As(err, &ip):
		out.Message = fmt.Sprintf("the plan has %s; nothing was changed", plural(len(ip.Problems), "problem", "problems"))
		phases := ip.PhasesRun
		if phases == nil {
			phases = []string{}
		}
		details["phases_run"] = phases
		for _, p := range ip.Problems {
			out.Problems = append(out.Problems, planProblem(ip.Path, p))
		}
		takeFirstProblem(&out)
		out.Actions = append(out.Actions, a.fixActions("spindle plan check --help", "fix the plan file and check it again")...)
	case errors.As(err, &se):
		code := contract.Code(se.Code)
		if code == "" {
			code = contract.Conflict
		}
		inner := a.classifyKnown(errors.Unwrap(err), contract.Error{Code: contract.Internal, Details: details})
		if inner.Retry != nil && inner.Code == code {
			out.Retry = inner.Retry
		}
		set(code, se.Fix, se.Note)
		for k, v := range se.Details {
			details[k] = v
		}
	case errors.As(err, &rl):
		out.Code = contract.RateLimited
		wait := syncer.DefaultRateLimitWait
		if rl.Quota {
			out.Code, wait = contract.QuotaExceeded, syncer.DefaultQuotaWait
		}
		source := "default"
		if rl.RetryAfter > 0 {
			wait, source = rl.RetryAfter, "header"
		}
		out.Retry = contract.NewRetry(a.clock().Add(wait), wait, rl.Bucket, out.Code, source)
	case errors.As(err, &bo):
		out.Code = contract.BackedOff
		out.Retry = backoffRetry(bo.Backoff)
		details["step"] = bo.Step
	case errors.Is(err, plan.ErrBackedOff):
		out.Code = contract.BackedOff
		out.Retry = contract.NewRetry(a.clock().Add(syncer.DefaultRateLimitWait), 0, "", contract.RateLimited, "heuristic")
	case errors.Is(err, plan.ErrStaleRead), errors.Is(err, syncer.ErrUnstable):
		out.Code = contract.StaleRead
	case errors.Is(err, spotify.ErrNoClientID):
		set(contract.ConfigMissing, "spindle config set client_id <client_id>", "set the client ID of your Spotify app")
		out.Actions = append(out.Actions, externalAction("create a Spotify app (Web API, redirect URI http://127.0.0.1:8765/callback)",
			"", "https://developer.spotify.com/dashboard"))
	case errors.Is(err, spotify.ErrNotLoggedIn), errors.Is(err, spotify.ErrReauth), errors.As(err, &ae) && ae.Status == 401:
		set(contract.AuthRequired, "spindle auth login", "log in to Spotify (opens a browser)")
	case errors.As(err, &ae) && ae.Status == 403:
		set(contract.Forbidden, "spindle auth status",
			"Spotify refused access: in development mode your account must be listed under User Management in the app's dashboard, and the app owner needs Premium; missing scopes also cause this")
	case errors.As(err, &ae) && ae.Status >= 500:
		out.Code = contract.SpotifyUnavailable
	case errors.As(err, &cfg):
		out.Code = contract.ConfigInvalid
		var value any
		if cfg.Source == "env" {
			value = cfg.Value
		}
		details["source"], details["name"], details["value"] = cfg.Source, cfg.Name, value
		out.Actions = append(out.Actions, a.fixActions("spindle config", "see where each setting comes from")...)
	case errors.Is(err, store.ErrNoDatabase):
		details["path"] = a.paths.DBFile()
		set(contract.NoDatabase, "spindle sync", "create the database with a first sync")
	case errors.As(err, &newer):
		details["db_version"], details["supported_version"] = newer.DB, newer.Supported
		out.Code = contract.DBSchemaNewer
	case errors.As(err, &older):
		details["db_version"], details["supported_version"] = older.DB, older.Supported
		set(contract.DBMigrationRequired, "spindle migrate", "upgrade the database; older spindles then refuse it")
	case errors.As(err, &ut):
		out.Code = contract.UnknownTag
		details["tag"] = ut.Tags[0]
		if len(ut.Tags) == 1 {
			out.Match = matchAny(ut.Matches[ut.Tags[0]])
		} else {
			for _, t := range ut.Tags {
				p := contract.NewProblem(contract.UnknownTag, "not in the tag vocabulary: "+t, nil)
				p.Value, p.Match = t, matchAny(ut.Matches[t])
				out.Problems = append(out.Problems, p)
			}
		}
		out.Actions = append(out.Actions, a.unknownTagActions(ut)...)
	case errors.As(err, &ve):
		code := contract.Conflict
		if ve.Unknown {
			code = contract.UnknownTag
		}
		fix := ve.Fix
		if fix == "" {
			fix = "spindle vocab ls"
		}
		set(code, fix, "")
	case errors.As(err, &inv):
		code := contract.InvalidValue
		if inv.Code != "" {
			code = inv.Code
		}
		set(code, a.cmdPath()+" --help", "")
	case errors.As(err, &km):
		details["expected"], details["got"] = km.Expected, km.Got
		out.Match = store.EmptyMatch(km.Expected, km.Query, true)
		set(contract.KindMismatch, a.cmdPath()+" --help", "")
	case errors.As(err, &amb):
		out.Code, out.Match = contract.Ambiguous, matchAny(amb.Match)
		if amb.Match != nil && amb.Match.Status == "none" {
			out.Code = contract.NotFound
		}
		out.Actions = append(out.Actions, a.pickCandidate(amb.Kind, amb.Query)...)
	case errors.As(err, &nf):
		out.Code, out.Match = contract.NotFound, matchAny(nf.Match)
		if nf.Match == nil {
			out.Match = store.EmptyMatch(nf.Kind, nf.Query, nf.ByID)
		} else if nf.Match.Candidates.Total > 0 {
			out.Actions = append(out.Actions, a.pickCandidate(nf.Kind, nf.Query)...)
		}
		switch {
		case !isSubjectType(nf.Kind):
		case nf.ByID:
			set(contract.NotFound, "spindle sync", "that ID is not stored locally: only your library, your own playlists, plays and top items are; sync if it is new")
		default:
			set(contract.NotFound, "spindle find "+shellQuote(strings.Join(strings.Fields(strings.ReplaceAll(nf.Query, " - ", " ")), " ")),
				"only your library, your own playlists, plays and top items are stored; run spindle sync if it is new")
		}
	case errors.Is(err, fsutil.ErrLocked):
		out.Code = contract.Locked
		lock := "sync"
		if strings.Contains(err.Error(), "token lock") {
			lock = "token"
		}
		details["lock"], details["holder"] = lock, nil
	case errors.Is(err, fsutil.ErrUnsupported):
		out.Code = contract.UnsupportedPlatform
	case store.IsBusy(err):
		out.Code = contract.Busy
	case errors.Is(err, context.Canceled) && a.signal() != "":
		out.Code = contract.Interrupted
		details["signal"] = a.signal()
	case errors.As(err, &urlErr), errors.As(err, &netErr):
		out.Code = contract.SpotifyUnavailable
	}
	return out
}

// matchAny keeps a nil match result nil in the error's any-typed field.
func matchAny(m *contract.MatchResult) any {
	if m == nil {
		return nil
	}
	return m
}

// cmdPath is the failed command's path ("spindle tag add"), or "spindle".
func (a *app) cmdPath() string {
	return strings.TrimSpace("spindle " + commandOf(append([]string{"spindle"}, a.argv...)))
}

func isSubjectType(kind string) bool {
	return kind == "track" || kind == "artist" || kind == "album" || kind == "playlist"
}

func backoffRetry(b syncer.Backoff) *contract.Retry {
	cause := contract.RateLimited
	if strings.Contains(b.Reason, "quota") {
		cause = contract.QuotaExceeded
	}
	return contract.NewRetry(b.Until, 0, b.Bucket, cause, "recorded")
}

// planProblem is a plan problem located in the plan read from path ("" for
// stdin), with its fix as an action.
func planProblem(path string, p plan.Problem) contract.Problem {
	src := contract.PlanSource{Kind: "stdin"}
	if path != "" {
		src = contract.PlanSource{Kind: "file", Path: &path}
	}
	cp := p.Contract(src)
	if p.Fix != "" {
		cp.Actions = fixActionsStatic(p.Fix, "")
	}
	return cp
}

// problemOf reports one batch item.
func (a *app) problemOf(p problem) contract.Problem {
	if p.ready != nil {
		return *p.ready
	}
	inner := a.classify(p.err)
	code := p.code
	if code == "" {
		code = inner.Code
	}
	cp := contract.NewProblem(code, p.err.Error(), p.loc)
	cp.Details, cp.Actions, cp.Match = inner.Details, inner.Actions, inner.Match
	if len(inner.Problems) == 1 {
		cp.Value, cp.Details = inner.Problems[0].Value, inner.Problems[0].Details
	}
	return cp
}

// firstProblem is the index of the first error in severity order, or -1.
func firstProblem(ps []contract.Problem) int {
	best, rank := -1, 99
	for i, p := range ps {
		if p.Severity != "error" {
			continue
		}
		r, ok := severity[p.Code.ExitCode()]
		if !ok {
			r = 5
		}
		if r < rank {
			best, rank = i, r
		}
	}
	return best
}

// takeFirstProblem gives a refused batch the code of its first problem in
// severity order, and that problem's details (which the code's schema may
// require), keeping details the batch already set.
func takeFirstProblem(out *contract.Error) {
	i := firstProblem(out.Problems)
	if i < 0 {
		out.Code = contract.Internal
		return
	}
	out.Code = out.Problems[i].Code
	for k, v := range out.Problems[i].Details {
		if _, ok := out.Details[k]; !ok {
			out.Details[k] = v
		}
	}
}

func locationText(l *contract.Location) string {
	switch {
	case l == nil:
		return "input"
	case l.Arg != nil:
		return fmt.Sprintf("argument %d", *l.Arg+1)
	case l.Line != nil:
		where := fmt.Sprintf("line %d", *l.Line)
		if l.Column != nil {
			where += fmt.Sprintf(", column %d", *l.Column)
		}
		if l.Source == "stdin" {
			where = "stdin " + where
		}
		if l.Pointer != nil && *l.Pointer != "" {
			where += " (" + *l.Pointer + ")"
		}
		return where
	case l.Pointer != nil && strings.HasPrefix(*l.Pointer, "/ops/"):
		var n int
		fmt.Sscanf(*l.Pointer, "/ops/%d", &n)
		return fmt.Sprintf("op %d", n+1)
	}
	return "plan"
}

// printError reports err on stderr, as an error document with --json, and
// returns the exit code.
func (a *app) printError(err error, partial *contract.Partial) int {
	e := a.classify(err)
	e.Partial = partial
	if a.jsonOut {
		writeJSONTo(a.stderr, contract.ErrorDocument{Schema: contract.ErrorSchema, Contract: contract.Version, Error: e})
		return e.ExitCode
	}
	s := a.errColor
	line := func(format string, args ...any) {
		for _, l := range strings.Split(fmt.Sprintf(format, args...), "\n") {
			fmt.Fprintf(a.stderr, "%s%s\n", a.logStamp, l)
		}
	}
	line("%s %s", s.wrap("1;31", "error:"), e.Message)
	for _, l := range candidateLines(e.Match) {
		line("  %s", l)
	}
	for _, p := range e.Problems {
		where := locationText(p.Location)
		if p.Location == nil && p.Value != nil {
			where = fmt.Sprint(p.Value)
		}
		line("  %s %s", s.bold(where+":"), p.Message)
		for _, l := range candidateLines(p.Match) {
			line("      %s", l)
		}
		for _, act := range p.Actions {
			line("      %s %s", s.green("fix:"), s.command(actionText(act)))
		}
	}
	if e.Retry != nil {
		if t, err := contract.ParseTime(e.Retry.NotBefore); err == nil {
			line("%s retry after %s", s.yellow("note:"), t.Local().Format("2006-01-02 15:04"))
		}
	}
	for i, act := range e.Actions {
		if act.Kind == "retry" {
			continue
		}
		if act.Description != "" && !strings.HasPrefix(act.Description, "run ") {
			line("%s %s", s.yellow("note:"), act.Description)
		}
		line("%s %s", s.green("fix:"), s.command(actionText(act)))
		if i >= 3 {
			break
		}
	}
	return e.ExitCode
}

// candidatesOf lists a match result's candidates for a person: the URI
// and a label of each (a tag suggestion's URI is its name). A lookup that
// found nothing lists none.
func candidatesOf(m any) [][2]string {
	r, ok := m.(*contract.MatchResult)
	if !ok || r == nil {
		return nil
	}
	var out [][2]string
	for _, c := range r.Candidates.Items {
		switch e := c.Entity.(type) {
		case contract.TrackEntity:
			names := make([]string, len(e.Artists))
			for i, a := range e.Artists {
				names[i] = a.Name
			}
			label := e.Name + " - " + strings.Join(names, ", ")
			if e.Album != nil {
				label += " (" + e.Album.Name + ")"
			}
			out = append(out, [2]string{e.URI, label})
		case contract.ArtistEntity:
			out = append(out, [2]string{e.URI, e.Name})
		case contract.AlbumEntity:
			out = append(out, [2]string{e.URI, e.Name})
		case contract.PlaylistRef:
			out = append(out, [2]string{e.URI, e.Name})
		case contract.TagEntity:
			out = append(out, [2]string{e.Tag, ""})
		}
	}
	return out
}

// candidateLines renders a match result's candidates: a line per entity,
// or one "did you mean" line for tag suggestions.
func candidateLines(m any) []string {
	var tags, lines []string
	for _, c := range candidatesOf(m) {
		if c[1] == "" {
			tags = append(tags, c[0])
			continue
		}
		lines = append(lines, c[0]+"  "+c[1])
	}
	if len(tags) > 0 {
		lines = append(lines, "did you mean "+strings.Join(tags, ", ")+"?")
	}
	return lines
}
