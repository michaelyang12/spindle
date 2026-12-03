package cli

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/michaelyang12/spindle/internal/contract"
	"github.com/michaelyang12/spindle/internal/jsontree"
)

// resolveInput is one resolve query: an argument, or a resolve line
// (urn:spindle:resolve-line:1) of stdin.
type resolveInput struct {
	raw    string
	interp *contract.Interpretation // a structured line's one reading
	why    *string
	loc    *contract.Location
}

// readResolveInputs gathers the query arguments, reading stdin as resolve
// lines for "-". A bad line refuses the batch.
func readResolveInputs(cmd *cobra.Command, args []string) ([]resolveInput, error) {
	if stdins := len(slices.DeleteFunc(slices.Clone(args), func(s string) bool { return s != "-" })); stdins > 1 {
		return nil, usageError(cmd, errors.New("- (stdin) may be given once"))
	}
	var out []resolveInput
	for i, arg := range args {
		if arg != "-" {
			out = append(out, resolveInput{raw: arg, loc: contract.ArgLocation(i)})
			continue
		}
		in, err := readJSONLines(cmd.InOrStdin(), "")
		if err != nil {
			return nil, err
		}
		var got []resolveInput
		for _, l := range in.lines {
			if q, ok := in.resolveLine(l); ok {
				got = append(got, q)
			}
		}
		if len(in.probs) > 0 {
			return nil, &batchError{msg: fmt.Sprintf("stdin has %s; nothing was resolved", plural(len(in.probs), "problem", "problems")),
				problems: sortProblems(in.probs), fix: "spindle resolve --help",
				note: "stdin holds one JSON value per line: a string such as \"Khruangbin - Texas Sun\", {\"query\": ...} or {\"artists\": [...], \"title\": ...}"}
		}
		if len(got) == 0 {
			return nil, usageError(cmd, errors.New("no queries given (stdin was empty)"))
		}
		out = append(out, got...)
	}
	return out, nil
}

// resolveLine checks one resolve line.
func (in *lineInput) resolveLine(l jsonLine) (resolveInput, bool) {
	q := resolveInput{loc: contract.LineLocation(in.path, l.num, "")}
	n := l.node
	switch n.Kind {
	case jsontree.String:
		s, ok := in.nonBlank(l.num, n, "")
		q.raw = s
		return q, ok
	case jsontree.Object:
	default:
		in.wrongType(l.num, n, "", "a string, {\"query\"} or {\"artists\", \"title\"}")
		return q, false
	}
	before := len(in.probs)
	if w := n.Get("why"); w != nil {
		if w.Kind != jsontree.String {
			in.wrongType(l.num, w, "/why", "a string")
		} else {
			why := w.Str
			q.why = &why
		}
	}
	if n.Get("artists") == nil && n.Get("title") == nil {
		in.closed(l.num, n, "", "version", "query", "why")
		if v := n.Get("query"); v == nil {
			in.add(contract.MissingField, l.num, "", "the line needs \"query\" (or \"artists\" and \"title\")", nil)
		} else {
			q.raw, _ = in.nonBlank(l.num, v, "/query")
		}
		return q, len(in.probs) == before
	}
	in.closed(l.num, n, "", "version", "artists", "title", "why")
	interp := contract.Interpretation{Artists: []string{}}
	if v := n.Get("artists"); v == nil {
		in.add(contract.MissingField, l.num, "", "the line needs \"artists\" with \"title\"", nil)
	} else if names, ok := in.stringList(l.num, v, "/artists"); ok {
		interp.Artists = names
	}
	if v := n.Get("title"); v == nil {
		in.add(contract.MissingField, l.num, "", "the line needs \"title\" with \"artists\"", nil)
	} else {
		interp.Title, _ = in.nonBlank(l.num, v, "/title")
	}
	if len(in.probs) > before {
		return q, false
	}
	q.raw = interp.Title
	if len(interp.Artists) > 0 {
		q.raw = strings.Join(interp.Artists, ", ") + " - " + interp.Title
	}
	q.interp = &interp
	return q, true
}
