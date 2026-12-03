// Actions: what an error offers to do next (docs/contract/errors.md).

package cli

import (
	"cmp"
	"regexp"
	"slices"
	"strings"

	"github.com/michaelyang12/spindle/internal/contract"
	"github.com/michaelyang12/spindle/internal/store"
)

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
		return []contract.Action{externalAction(cmp.Or(note, "run this in a shell"), fix, "")}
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
	case slices.ContainsFunc(argv, func(s string) bool { return slices.Contains(contract.Overrides, s) }):
		kind = "override"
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
	return name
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
