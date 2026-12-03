package cli

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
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
		out.Code = firstBySeverity(out.Problems)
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
		amb     *store.AmbiguousError
		nf      *store.NotFoundError
		ut      *store.UnknownTagError
		ve      *store.VocabError
		inv     *store.InvalidError
		newer   *store.SchemaNewerError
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
		details["apply_id"], details["steps_done"], details["steps_total"] = ape.PlanID, ape.Done, ape.Total
		playlists := ape.Playlists
		if playlists == nil {
			playlists = []string{}
		}
		details["playlists"] = playlists
		out.Actions = append(out.Actions, a.fixActions(fmt.Sprintf("spindle undo --plan %d -o <undo.json>", ape.PlanID),
			"roll the playlists back instead of resuming")...)
	case errors.As(err, &ip):
		out.Message = fmt.Sprintf("the plan has %s; nothing was changed", plural(len(ip.Problems), "problem", "problems"))
		for _, p := range ip.Problems {
			out.Problems = append(out.Problems, planProblem(ip.Path, p))
		}
		out.Code = firstBySeverity(out.Problems)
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
		set(contract.InvalidValue, a.cmdPath()+" --help", "")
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

// unknownTagActions offers the vocabulary, then (for the first unknown
// word) mapping it to an existing tag, or adding it once the person agrees.
func (a *app) unknownTagActions(ut *store.UnknownTagError) []contract.Action {
	acts := a.fixActions("spindle vocab ls", "see the vocabulary")
	if strings.HasPrefix(commandOf(append([]string{"spindle"}, a.argv...)), "tag ls") {
		return acts
	}
	word := ut.Tags[0]
	alias := a.fixActions("spindle vocab alias "+shellQuote(word)+" <tag>", "map the word to an existing tag")
	add := a.fixActions("spindle vocab add "+shellQuote(word)+" --kind <kind>", "add the word as a new tag, only if the person agrees the vocabulary needs it")
	add[0].Params["kind"] = contract.Param{Type: "string", Description: "<mood|energy|context|genre>"}
	if len(ut.Suggestions[word]) == 0 {
		return append(append(add, alias...), acts...)
	}
	return append(append(acts, alias...), add...)
}

// pickCandidate is the rerun of the failed command with the ambiguous query
// replaced by a candidate's URI.
func (a *app) pickCandidate(kind, query string) []contract.Action {
	i := slices.IndexFunc(a.argv, func(s string) bool { return s == query || s == kind+":"+query })
	if i < 0 {
		return nil
	}
	argv := append([]string{"spindle"}, a.argv...)
	argv[i+1] = "{uri}"
	from := "/error/match/candidates/items/*/entity/uri"
	spec, _ := contract.FindCommand(commandOf(argv))
	return []contract.Action{{Kind: "rerun_with", Description: "rerun with one of the candidates", Argv: argv,
		Params:               map[string]contract.Param{"uri": {Type: "string", From: &from, Description: "<one of the candidate URIs>"}},
		RequiresConfirmation: spec.Effects.RequiresConfirmation, SpendsQuota: bucketsOf(spec)}}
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
	r := contract.NewRetry(b.Until, 0, b.Bucket, cause, "recorded")
	return r
}

// planProblem locates a plan problem at its op.
func planProblem(path string, p plan.Problem) contract.Problem {
	pointer := ""
	if p.Op > 0 {
		pointer = fmt.Sprintf("/ops/%d", p.Op-1)
	}
	code := contract.Code(p.Code)
	if code == "" {
		code = contract.InvalidValue
	}
	cp := contract.NewProblem(code, p.Message, contract.FileLocation(path, pointer))
	if p.Fix != "" {
		cp.Actions = fixActionsStatic(p.Fix, "")
	}
	return cp
}

// problemOf reports one batch item.
func (a *app) problemOf(p problem) contract.Problem {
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

func firstBySeverity(ps []contract.Problem) contract.Code {
	best := contract.Internal
	rank := 99
	for _, p := range ps {
		if p.Severity != "error" {
			continue
		}
		r, ok := severity[p.Code.ExitCode()]
		if !ok {
			r = 5
		}
		if r < rank {
			best, rank = p.Code, r
		}
	}
	return best
}

func locationText(l *contract.Location) string {
	switch {
	case l == nil:
		return "input"
	case l.Arg != nil:
		return fmt.Sprintf("argument %d", *l.Arg+1)
	case l.Line != nil && l.Source == "stdin":
		return fmt.Sprintf("stdin line %d", *l.Line)
	case l.Line != nil:
		return fmt.Sprintf("line %d", *l.Line)
	case l.Pointer != nil && strings.HasPrefix(*l.Pointer, "/ops/"):
		var n int
		fmt.Sscanf(*l.Pointer, "/ops/%d", &n)
		return fmt.Sprintf("op %d", n+1)
	}
	return "plan"
}

// retryActions are the first actions of a retry-class error: rerun the
// same command once not_before has passed and, where Spotify asked spindle
// to wait, the override that ignores it.
func (a *app) retryActions(e contract.Error) []contract.Action {
	argv := append([]string{"spindle"}, a.argv...)
	argv = slices.DeleteFunc(argv, func(s string) bool { return s == "--force" })
	spec, _ := contract.FindCommand(commandOf(argv))
	nb := e.Retry.NotBefore
	out := []contract.Action{{Kind: "retry", Description: "rerun once not_before has passed", Argv: argv,
		Params: map[string]contract.Param{}, NotBefore: &nb, SpendsQuota: bucketsOf(spec), Shell: nil, URL: nil}}
	if e.Code == contract.BackedOff && spec.Effects.Spotify.GatedByBackoffs {
		out = append(out, contract.Action{Kind: "override", Description: "ignore Spotify's back-off and call it now; may spend more quota",
			Argv: append(slices.Clone(argv), "--force"), Params: map[string]contract.Param{}, RequiresConfirmation: true,
			SpendsQuota: bucketsOf(spec)})
	}
	return out
}

func bucketsOf(spec contract.CommandSpec) []string {
	out := []string{}
	for _, b := range spec.Effects.Spotify.Buckets {
		out = append(out, b.Bucket)
	}
	return out
}

// commandOf finds the longest command path at the start of argv (after
// "spindle").
func commandOf(argv []string) string {
	words := argv[1:]
	for n := min(len(words), 3); n > 0; n-- {
		path := strings.Join(words[:n], " ")
		if _, ok := contract.FindCommand(path); ok {
			return path
		}
	}
	return ""
}

// fixActions turns a fix command line into an action, keeping the
// caller's --json.
func (a *app) fixActions(fix, note string) []contract.Action {
	acts := fixActionsStatic(fix, note)
	for i, act := range acts {
		if a.jsonOut && act.Argv != nil && !slices.Contains(act.Argv, "--json") && act.Kind != "help" {
			acts[i].Argv = append(slices.Clone(act.Argv), "--json")
		}
	}
	return acts
}

// placeholders matches the <...> parts of a fix command line.
var placeholders = regexp.MustCompile(`<[^<>]*>`)

// fixActionsStatic converts a command line such as "spindle show track
// <one of the candidate IDs>" into an action: argv elements holding a
// <placeholder> become {name} parameters. Lines that are not a plain
// spindle command (pipelines, crontab) become external actions.
func fixActionsStatic(fix, note string) []contract.Action {
	if fix == "" {
		return nil
	}
	words, ok := splitCommand(fix)
	if !ok || len(words) == 0 || words[0] != "spindle" || strings.ContainsAny(placeholders.ReplaceAllString(fix, ""), "|<>;&") {
		return []contract.Action{externalAction(cmpOr(note, "run this in a shell"), fix, "")}
	}
	params := map[string]contract.Param{}
	argv := make([]string, len(words))
	for i, w := range words {
		if !strings.Contains(w, "<") || !strings.Contains(w, ">") {
			argv[i] = w
			continue
		}
		name := paramName(w)
		for params[name].Description != "" && params[name].Description != w {
			name += "_2"
		}
		typ := "string"
		if strings.Contains(w, ".json") || strings.Contains(w, "file") {
			typ = "path"
		}
		params[name] = contract.Param{Type: typ, Description: w}
		argv[i] = "{" + name + "}"
	}
	path := commandOf(argv)
	spec, _ := contract.FindCommand(path)
	kind := "run"
	switch {
	case slices.Contains(argv, "--help"):
		kind = "help"
	case spec.Effects.UserOnly:
		kind = "user_only"
	case len(params) > 0:
		kind = "rerun_with"
	case slices.Contains(spec.Effects.Idempotency, "read_only"):
		kind = "inspect"
	}
	confirm := spec.Effects.RequiresConfirmation || slices.ContainsFunc(argv, func(s string) bool { return slices.Contains(contract.Overrides, s) })
	if confirm && kind == "run" {
		for _, o := range contract.Overrides {
			if slices.Contains(argv, o) {
				kind = "override"
			}
		}
	}
	desc := note
	switch {
	case desc != "":
	case kind == "help":
		desc = "see the command's help"
	case path != "":
		desc = "run spindle " + path
	default:
		desc = "run this command"
	}
	quota := bucketsOf(spec)
	if kind == "help" {
		quota = []string{}
	}
	return []contract.Action{{Kind: kind, Description: desc, Argv: argv, Params: params,
		RequiresConfirmation: confirm || kind == "user_only", SpendsQuota: quota}}
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func externalAction(desc, shell, link string) contract.Action {
	act := contract.Action{Kind: "external", Description: desc, Params: map[string]contract.Param{},
		RequiresConfirmation: true, SpendsQuota: []string{}}
	if shell != "" {
		act.Shell = &shell
	}
	if link != "" {
		act.URL = &link
	}
	return act
}

// paramName makes a parameter name from a placeholder such as "<plan.json>"
// or "track:<one of the candidate IDs>".
func paramName(w string) string {
	inner := w
	if i, j := strings.Index(w, "<"), strings.LastIndex(w, ">"); i >= 0 && j > i {
		inner = w[i+1 : j]
	}
	var b strings.Builder
	under := false
	for _, r := range strings.ToLower(inner) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			if under && b.Len() > 0 {
				b.WriteByte('_')
			}
			b.WriteRune(r)
			under = false
		} else {
			under = true
		}
	}
	name := b.String()
	switch {
	case strings.Contains(name, "candidate"):
		return "id"
	case name == "plan_json", name == "undo_json":
		return "file"
	case name == "":
		return "value"
	}
	if len(name) > 32 {
		name = strings.TrimRight(name[:32], "_")
	}
	if name[0] >= '0' && name[0] <= '9' {
		name = "v_" + name
	}
	return strings.ReplaceAll(name, "_", "_")
}

// splitCommand splits a command line written for a POSIX shell into words,
// honouring single and double quotes.
func splitCommand(s string) ([]string, bool) {
	var words []string
	var cur strings.Builder
	in, quote := false, rune(0)
	for _, r := range s {
		switch {
		case quote != 0 && r == quote:
			quote = 0
		case quote != 0:
			cur.WriteRune(r)
		case r == '\'' || r == '"':
			quote, in = r, true
		case r == ' ' || r == '\t':
			if in {
				words = append(words, cur.String())
				cur.Reset()
				in = false
			}
		default:
			cur.WriteRune(r)
			in = true
		}
	}
	if quote != 0 {
		return nil, false
	}
	if in {
		words = append(words, cur.String())
	}
	return words, true
}

func dedupeActions(acts []contract.Action) []contract.Action {
	out := []contract.Action{}
	seen := map[string]bool{}
	for _, act := range acts {
		key := act.Kind + "\x00" + strings.Join(act.Argv, "\x00")
		if act.Shell != nil {
			key += *act.Shell
		}
		if act.URL != nil {
			key += *act.URL
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, act)
	}
	return out
}

// actionText renders an action for a person: its argv with each {name}
// written as its placeholder, or its shell line or URL.
func actionText(act contract.Action) string {
	switch {
	case act.Shell != nil:
		return *act.Shell
	case act.Argv == nil && act.URL != nil:
		return *act.URL
	}
	words := make([]string, 0, len(act.Argv))
	for _, w := range act.Argv {
		if w == "--json" {
			continue
		}
		if strings.HasPrefix(w, "{") && strings.HasSuffix(w, "}") {
			if p, ok := act.Params[w[1:len(w)-1]]; ok {
				words = append(words, p.Description)
				continue
			}
		}
		words = append(words, shellQuote(w))
	}
	return strings.Join(words, " ")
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
