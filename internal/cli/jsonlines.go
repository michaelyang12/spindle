package cli

import (
	"bytes"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"

	"github.com/michaelyang12/spindle/internal/contract"
	"github.com/michaelyang12/spindle/internal/jsontree"
	"github.com/michaelyang12/spindle/internal/planfile"
)

// maxLineBytes is the longest JSON Lines line accepted, terminator excluded
// (docs/contract/inputs.md).
const maxLineBytes = 1 << 20

// jsonLine is one value line of a JSON Lines input.
type jsonLine struct {
	num  int // 1-based line number
	node *jsontree.Node
}

// lineInput is a JSON Lines input read whole: its value lines and every
// problem found in them. path is "" for stdin.
type lineInput struct {
	path    string
	lines   []jsonLine
	probs   []problem
	version *int // the first version a line declared
	vline   int
}

// readJSONLines reads r by the rules of inputs.md: whitespace-only lines are
// skipped but counted, # lines, overlong lines, syntax errors and bad
// versions are problems. Every line is read; problems collect in probs.
func readJSONLines(r io.Reader, path string) (*lineInput, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	in := &lineInput{path: path}
	raw := bytes.Split(data, []byte("\n"))
	if len(raw) > 0 && len(raw[len(raw)-1]) == 0 {
		raw = raw[:len(raw)-1]
	}
	for i, line := range raw {
		num := i + 1
		line = bytes.TrimSuffix(line, []byte("\r"))
		trimmed := bytes.TrimSpace(line)
		switch {
		case len(line) > maxLineBytes:
			in.add(contract.LineTooLong, num, "", fmt.Sprintf("the line is %d bytes; the limit is %d", len(line), maxLineBytes), nil)
			continue
		case len(trimmed) == 0 && !bytes.HasPrefix(line, []byte("\xef\xbb\xbf")):
			continue
		case trimmed[0] == '#':
			in.add(contract.CommentNotAllowed, num, "", "JSON Lines inputs have no comments; put rationale in the data (reason, why)", nil)
			continue
		}
		node, err := jsontree.Parse(line)
		if err != nil {
			se := err.(*jsontree.SyntaxError)
			p := in.problem(contract.JSONSyntax, num, "", "not JSON: "+se.Msg, nil)
			col := se.Column
			p.Location.Column = &col
			in.probs = append(in.probs, problem{ready: &p})
			continue
		}
		in.checkVersion(num, node)
		in.lines = append(in.lines, jsonLine{num: num, node: node})
	}
	return in, nil
}

func (in *lineInput) checkVersion(num int, n *jsontree.Node) {
	v := n.Get("version")
	if n.Kind != jsontree.Object || v == nil {
		return
	}
	ver, ok := v.Integer()
	switch {
	case !ok:
		in.add(contract.InvalidType, num, "/version", "version must be the integer 1", v.Value())
		return
	case ver != 1:
		in.add(contract.VersionUnsupported, num, "/version", fmt.Sprintf("version %d is not supported; this spindle reads version 1", ver), ver)
	}
	if in.version == nil {
		in.version, in.vline = &ver, num
		return
	}
	if *in.version != ver {
		p := in.problem(contract.VersionMixed, num, "/version", fmt.Sprintf("version %d, but line %d declares %d", ver, in.vline, *in.version), ver)
		p.Related = append(p.Related, *contract.LineLocation(in.path, in.vline, "/version"))
		in.probs = append(in.probs, problem{ready: &p})
	}
}

func (in *lineInput) problem(code contract.Code, num int, ptr, msg string, value any) contract.Problem {
	p := contract.NewProblem(code, msg, contract.LineLocation(in.path, num, ptr))
	p.Value = value
	return p
}

func (in *lineInput) add(code contract.Code, num int, ptr, msg string, value any) {
	p := in.problem(code, num, ptr, msg, value)
	in.probs = append(in.probs, problem{ready: &p})
}

// closed reports unknown keys of object n.
func (in *lineInput) closed(num int, n *jsontree.Node, ptr string, allowed ...string) {
	for _, m := range n.Members {
		if !slices.Contains(allowed, m.Key) {
			p := in.problem(contract.UnknownField, num, ptr+"/"+m.Key,
				fmt.Sprintf("unknown key %q (allowed: %s)", m.Key, strings.Join(allowed, ", ")), m.Val.Value())
			p.Details["allowed"] = allowed
			in.probs = append(in.probs, problem{ready: &p})
		}
	}
}

func (in *lineInput) wrongType(num int, n *jsontree.Node, ptr, want string) {
	p := in.problem(contract.InvalidType, num, ptr, fmt.Sprintf("%s must be %s, not %s", lineLabel(ptr), want, n.TypeName()), n.Value())
	p.Details["expected"], p.Details["got"] = want, n.TypeName()
	in.probs = append(in.probs, problem{ready: &p})
}

// nonBlank reads a string that must hold more than whitespace.
func (in *lineInput) nonBlank(num int, n *jsontree.Node, ptr string) (string, bool) {
	if n.Kind != jsontree.String {
		in.wrongType(num, n, ptr, "a string")
		return "", false
	}
	if strings.TrimSpace(n.Str) == "" {
		in.add(contract.InvalidValue, num, ptr, lineLabel(ptr)+" is blank", n.Str)
		return "", false
	}
	return n.Str, true
}

// strings reads an array of non-blank, distinct strings.
func (in *lineInput) stringList(num int, n *jsontree.Node, ptr string) ([]string, bool) {
	if n.Kind != jsontree.Array {
		in.wrongType(num, n, ptr, "an array of strings")
		return nil, false
	}
	out, ok := []string{}, true
	for i, it := range n.Items {
		p := fmt.Sprintf("%s/%d", ptr, i)
		s, good := in.nonBlank(num, it, p)
		switch {
		case !good:
			ok = false
		case slices.Contains(out, s):
			in.add(contract.InvalidValue, num, p, fmt.Sprintf("%q is listed twice", s), s)
			ok = false
		default:
			out = append(out, s)
		}
	}
	return out, ok
}

var (
	subjectURIRe = regexp.MustCompile(`^(spotify:(track|artist|album|playlist):[0-9A-Za-z]+|https://open\.spotify\.com/(intl-[a-z-]+/)?(track|artist|album|playlist)/[0-9A-Za-z]+([?#].*)?)$`)
	base62Re     = regexp.MustCompile(`^[0-9A-Za-z]+$`)
)

// subjectRef reads a subject (urn:spindle:subject-line:1) at ptr: a string
// in the subject grammar, {uri} or {type, id}. It returns the reference as
// parseSubject takes it.
func (in *lineInput) subjectRef(num int, n *jsontree.Node, ptr string) (string, bool) {
	switch n.Kind {
	case jsontree.String:
		return in.nonBlank(num, n, ptr)
	case jsontree.Object:
	default:
		in.wrongType(num, n, ptr, "a string, {\"uri\"} or {\"type\", \"id\"}")
		return "", false
	}
	if n.Get("uri") != nil {
		in.closed(num, n, ptr, "version", "uri")
		u := n.Get("uri")
		if u.Kind != jsontree.String {
			in.wrongType(num, u, ptr+"/uri", "a string")
			return "", false
		}
		if !subjectURIRe.MatchString(u.Str) {
			in.add(contract.InvalidURI, num, ptr+"/uri", fmt.Sprintf("%q is not a Spotify track, artist, album or playlist URI or URL", u.Str), u.Str)
			return "", false
		}
		return u.Str, true
	}
	in.closed(num, n, ptr, "version", "type", "id")
	typ, id := n.Get("type"), n.Get("id")
	ok := true
	for _, f := range []struct {
		key string
		v   *jsontree.Node
	}{{"type", typ}, {"id", id}} {
		if f.v == nil {
			in.add(contract.MissingField, num, ptr, fmt.Sprintf("%s needs %q (or give \"uri\")", lineLabel(ptr), f.key), nil)
			ok = false
		} else if f.v.Kind != jsontree.String {
			in.wrongType(num, f.v, ptr+"/"+f.key, "a string")
			ok = false
		}
	}
	if !ok {
		return "", false
	}
	if !slices.Contains([]string{"track", "artist", "album", "playlist"}, typ.Str) {
		p := in.problem(contract.InvalidValue, num, ptr+"/type", fmt.Sprintf("type %q is not track, artist, album or playlist", typ.Str), typ.Str)
		p.Details["allowed"] = []string{"track", "artist", "album", "playlist"}
		in.probs = append(in.probs, problem{ready: &p})
		return "", false
	}
	if !base62Re.MatchString(id.Str) {
		in.add(contract.InvalidValue, num, ptr+"/id", fmt.Sprintf("%q is not a Spotify ID", id.Str), id.Str)
		return "", false
	}
	return "spotify:" + typ.Str + ":" + id.Str, true
}

// lineLabel names the value at a pointer in messages.
func lineLabel(ptr string) string {
	if ptr == "" {
		return "the line"
	}
	return strings.TrimPrefix(ptr, "/")
}

// sortProblems orders batch problems by location: line (or argument), then
// JSON Pointer, as errors.md requires.
func sortProblems(ps []problem) []problem {
	out := slices.Clone(ps)
	loc := func(p problem) *contract.Location {
		if p.ready != nil {
			return p.ready.Location
		}
		return p.loc
	}
	key := func(l *contract.Location) (int, string) {
		if l == nil {
			return 0, ""
		}
		n := 0
		switch {
		case l.Line != nil:
			n = *l.Line
		case l.Arg != nil:
			n = *l.Arg
		}
		ptr := ""
		if l.Pointer != nil {
			ptr = *l.Pointer
		}
		return n, ptr
	}
	slices.SortStableFunc(out, func(a, b problem) int {
		an, ap := key(loc(a))
		bn, bp := key(loc(b))
		if an != bn {
			return an - bn
		}
		return planfile.ComparePointers(ap, bp)
	})
	return out
}
