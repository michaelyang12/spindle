package cli

import (
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/michaelyang12/spindle/internal/contract"
	"github.com/michaelyang12/spindle/internal/spotify"
	"github.com/michaelyang12/spindle/internal/store"
)

const subjectHelp = `A subject is a Spotify URI or URL, or <type>:<ref> where type is track,
artist, album or playlist and ref is an ID or a name as for spindle show
(for tracks and albums, "artist - title"). Pass - to read subjects from
stdin as JSON Lines (docs/contract/inputs.md): one JSON string in that
grammar, {"uri": "..."} or {"type": "track", "id": "..."} per line, for
example from jq '.data.items[].uri' (without -r).`

const vocabHelp = `Kinds: mood is the feeling (warm, dark), energy the intensity on one
scale (low < mid < high < peak; one per subject, so adding one replaces the
last), context when to play it (focus, dinner), genre a broad bucket (spindle
profile and top tags count genres from these). Tags are not inherited: an artist's tag
does not apply to its tracks. "-" and "_" read as spaces (late-night is late
night); quote multi-word tags and r&b in the shell.`

// spotifyRef extracts the type and ID from a Spotify URI or open.spotify.com
// URL.
func spotifyRef(s string) (kind, id string, ok bool) {
	if k, id, ok := spotify.ParseURI(s); ok {
		return k, id, true
	}
	u, err := url.Parse(s)
	if err != nil || !strings.HasSuffix(u.Host, "spotify.com") {
		return "", "", false
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) > 0 && strings.HasPrefix(parts[0], "intl-") {
		parts = parts[1:]
	}
	if len(parts) < 2 || parts[1] == "" {
		return "", "", false
	}
	return parts[0], parts[1], true
}

// parseSubject resolves one subject reference through q, returning the
// subject and the match that chose it.
func parseSubject(cmd *cobra.Command, q store.Querier, s string) (store.Subject, *contract.MatchResult, error) {
	s = strings.TrimSpace(s)
	typ, ref := "", s
	if t, r, ok := strings.Cut(s, ":"); ok && slices.Contains(store.SubjectTypes, t) {
		typ, ref = t, strings.TrimSpace(r)
	}
	if kind, id, ok := spotifyRef(ref); ok {
		switch {
		case !slices.Contains(store.SubjectTypes, kind):
			return store.Subject{}, nil, usageError(cmd, fmt.Errorf("%q is a %s; only a %s can be judged", s, kind, strings.Join(store.SubjectTypes, ", ")))
		case typ != "" && kind != typ:
			return store.Subject{}, nil, usageError(cmd, fmt.Errorf("%q is a %s, not a %s", s, kind, typ))
		}
		return store.LookupSubject(cmd.Context(), q, kind, "spotify:"+kind+":"+id)
	}
	if typ == "" || ref == "" {
		return store.Subject{}, nil, usageError(cmd, fmt.Errorf("subject %q is not a Spotify URI or URL, or <type>:<ref> such as track:\"Khruangbin - Maria También\"", s))
	}
	return store.LookupSubject(cmd.Context(), q, typ, ref)
}

// subjectInput is one subject reference given to tag add, tag rm or note:
// an argument, or a line of stdin.
type subjectInput struct {
	ref string
	loc *contract.Location
}

// readSubjectInputs gathers subject arguments, reading stdin as subject
// lines (urn:spindle:subject-line:1) for "-". A bad line refuses the batch.
func readSubjectInputs(cmd *cobra.Command, args []string) ([]subjectInput, error) {
	if stdins := len(slices.DeleteFunc(slices.Clone(args), func(s string) bool { return s != "-" })); stdins > 1 {
		return nil, usageError(cmd, errors.New("- (stdin) may be given once"))
	}
	var out []subjectInput
	for i, arg := range args {
		if arg != "-" {
			out = append(out, subjectInput{arg, contract.ArgLocation(i)})
			continue
		}
		in, err := readJSONLines(cmd.InOrStdin(), "")
		if err != nil {
			return nil, err
		}
		var refs []subjectInput
		for _, l := range in.lines {
			if ref, ok := in.subjectRef(l.num, l.node, ""); ok {
				refs = append(refs, subjectInput{ref, contract.LineLocation("", l.num, "")})
			}
		}
		if len(in.probs) > 0 {
			return nil, &batchError{msg: fmt.Sprintf("stdin has %s; nothing was recorded", plural(len(in.probs), "problem", "problems")),
				problems: sortProblems(in.probs), fix: cmd.CommandPath() + " --help", note: "stdin holds one JSON value per line: a string such as \"artist:Khruangbin\", {\"uri\": ...} or {\"type\": ..., \"id\": ...}"}
		}
		if len(refs) == 0 {
			return nil, usageError(cmd, errors.New("no subjects given (stdin was empty)"))
		}
		out = append(out, refs...)
	}
	return out, nil
}

// resolvedSubject is a subject input resolved: index is its position among
// the inputs (the first, for a subject given twice).
type resolvedSubject struct {
	index   int
	loc     *contract.Location
	subject store.Subject
	match   *contract.MatchResult
}

// resolveSubjects resolves subject inputs through q, once per distinct
// subject, or returns an error listing every input that could not be used.
func resolveSubjects(cmd *cobra.Command, q store.Querier, inputs []subjectInput) ([]resolvedSubject, error) {
	var out []resolvedSubject
	var problems []problem
	var first error
	for i, in := range inputs {
		s, m, err := parseSubject(cmd, q, in.ref)
		if err != nil {
			if first == nil {
				first = err
			}
			problems = append(problems, newProblem(in.loc, err))
			continue
		}
		if !slices.ContainsFunc(out, func(r resolvedSubject) bool { return r.subject.Type == s.Type && r.subject.ID == s.ID }) {
			out = append(out, resolvedSubject{index: i, loc: in.loc, subject: s, match: m})
		}
	}
	switch {
	case len(problems) == 0:
		return out, nil
	case len(inputs) == 1:
		return nil, first
	}
	return nil, &batchError{msg: fmt.Sprintf("%d of %d subjects could not be used; nothing was recorded", len(problems), len(inputs)),
		problems: problems, fix: "spindle find <name>", note: "fix or drop those subjects, then rerun"}
}

// editionWarnings are the edition_match warnings of the subjects an edition
// match decided (a stricter consumer may refuse them).
func editionWarnings(subs []resolvedSubject) []contract.Problem {
	out := []contract.Problem{}
	for _, r := range subs {
		if r.match == nil || r.match.Top == nil || r.match.Top.MatchType != "edition" {
			continue
		}
		w := contract.NewWarning(contract.EditionMatch, fmt.Sprintf("%q matched %s by edition (another release of the same title)", r.match.Query.Raw, r.subject.Name))
		w.Location = r.loc
		out = append(out, w)
	}
	return out
}

// subjectRef is a subject's closed reference, for write results.
func subjectRef(cmd *cobra.Command, q store.Querier, s store.Subject) (any, error) {
	return store.SubjectRefOr(cmd.Context(), q, s.Type, s.ID)
}

// splitSubjects splits arguments into the leading subjects (anything with a
// ":", or - for stdin) and the tags after them. Tags never contain ":".
func splitSubjects(args []string) (subs, tags []string) {
	i := 0
	for i < len(args) && (args[i] == "-" || strings.Contains(args[i], ":")) {
		i++
	}
	return args[:i], args[i:]
}
