// Package planfile reads and hashes plan files, format 1
// (urn:spindle:plan:1, docs/contract/inputs.md). It parses by key, so every
// problem is located by JSON Pointer, line and column, and every problem of
// a file is reported in one pass. It depends on nothing else in spindle, so
// the store can hash recorded plans in SQL.
package planfile

import (
	"fmt"
	"github.com/michaelyang12/spindle/internal/jsontree"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Version is the plan format this package reads and writes.
const Version = 1

// OpNames are the operations a plan may contain.
var OpNames = []string{"create", "add", "remove", "reorder", "set", "rename", "delete", "restore"}

// opKeys lists the keys each op takes besides op and why.
var opKeys = map[string][]string{
	"create":  {"name", "description", "public", "tracks"},
	"add":     {"playlist", "tracks", "position", "allow_duplicates"},
	"remove":  {"playlist", "tracks", "all_copies"},
	"reorder": {"playlist", "tracks"},
	"set":     {"playlist", "tracks"},
	"rename":  {"playlist", "name", "description"},
	"delete":  {"playlist", "playlists"},
	"restore": {"playlist", "playlists", "public"},
}

// Plan is a parsed plan file.
type Plan struct {
	// VersionMissing is set when the file had no version; it is read as 1.
	VersionMissing bool
	Description    *string
	Undoes         *Undoes
	Ops            []Op
	// Warnings are problems that do not refuse the plan.
	Warnings []Problem
	// offsets maps each value's pointer to its byte offset in data.
	offsets map[string]int
	data    []byte
}

// Undoes links a plan written by undo to the apply it reverts.
type Undoes struct {
	ApplyID      int64    `json:"apply_id"`
	Playlists    []string `json:"playlists"`
	LaterApplies []int64  `json:"later_applies"`
}

// Op is one change. Playlist is a playlist reference as given (an ID, URI,
// URL or name); Playlists is the list form of delete and restore, nil for
// the single form. Tracks are canonical URIs (URLs become URIs), with
// TrackWhy the why of each, nil when none.
type Op struct {
	Op              string
	Why             *string
	Playlist        string
	Playlists       []string
	Name            string
	Description     *string
	Public          *bool
	Tracks          []string
	TrackWhy        []*string
	Position        *int
	AllowDuplicates bool
	AllCopies       bool
}

// Refs are the playlists the op names: Playlists, or Playlist alone.
func (o Op) Refs() []string {
	if o.Playlists != nil {
		return o.Playlists
	}
	if o.Playlist == "" {
		return nil
	}
	return []string{o.Playlist}
}

// RefPointer is the pointer of the op's i-th playlist reference.
func (o Op) RefPointer(op, i int) string {
	if o.Playlists != nil {
		return fmt.Sprintf("/ops/%d/playlists/%d", op, i)
	}
	return fmt.Sprintf("/ops/%d/playlist", op)
}

// Problem is one thing wrong with a plan, or a warning. Pointer is nil for
// a syntax error.
type Problem struct {
	Code     string
	Severity string // error or warning
	Message  string
	Pointer  *string
	Line     int // 1-based; 0 when unknown
	Column   int
	Phase    string // syntax, schema, resolve, simulate
	Value    any
	Details  map[string]any
	// Related are pointers of other elements involved.
	Related []string
	// Fix is a command line that resolves it, or "".
	Fix string
	// Match is a *contract.MatchResult for not_found and ambiguous.
	Match any
}

// InvalidError lists every problem of a refused plan.
type InvalidError struct {
	Problems []Problem
	// PhasesRun are the validation passes that ran.
	PhasesRun []string
}

func (e *InvalidError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "the plan has %d problem(s)", len(e.Problems))
	for _, p := range e.Problems {
		b.WriteString("\n  " + p.Where() + ": " + p.Message)
	}
	return b.String()
}

// Where names a problem's place for people: "line 4 (/ops/0/tracks/2)".
func (p Problem) Where() string {
	switch {
	case p.Pointer == nil:
		return fmt.Sprintf("line %d, column %d", p.Line, p.Column)
	case *p.Pointer == "":
		return "plan"
	case p.Line > 0:
		return fmt.Sprintf("line %d (%s)", p.Line, *p.Pointer)
	}
	return *p.Pointer
}

// Locate is the line and column where the value at pointer starts, or the
// nearest enclosing value that exists; 0, 0 when unknown.
func (p *Plan) Locate(pointer string) (line, col int) {
	if p == nil || p.offsets == nil {
		return 0, 0
	}
	for {
		if off, ok := p.offsets[pointer]; ok {
			return jsontree.LineCol(p.data, off)
		}
		i := strings.LastIndexByte(pointer, '/')
		if i < 0 {
			return 0, 0
		}
		pointer = pointer[:i]
	}
}

// NewProblem is a problem at pointer, located in the plan's file.
func (p *Plan) NewProblem(code, phase, pointer, msg string) Problem {
	ptr := pointer
	line, col := p.Locate(pointer)
	return Problem{Code: code, Severity: "error", Message: msg, Pointer: &ptr, Line: line, Column: col, Phase: phase, Details: map[string]any{}}
}

var (
	trackRe    = regexp.MustCompile(`^(spotify:(track|episode):[0-9A-Za-z]{22}|spotify:local:.+|https://open\.spotify\.com/(intl-[a-z-]+/)?(track|episode)/[0-9A-Za-z]{22}([?#].*)?)$`)
	trackURLRe = regexp.MustCompile(`^https://open\.spotify\.com/(?:intl-[a-z-]+/)?(track|episode)/([0-9A-Za-z]{22})`)
	listURIRe  = regexp.MustCompile(`^spotify:playlist:([0-9A-Za-z]+)$`)
	listURLRe  = regexp.MustCompile(`^https://open\.spotify\.com/(?:intl-[a-z-]+/)?playlist/([0-9A-Za-z]+)(?:[?#].*)?$`)
	nonBlank   = regexp.MustCompile(`\S`)
)

// CanonicalTrack is a track item's URI: URLs become URIs.
func CanonicalTrack(s string) string {
	if m := trackURLRe.FindStringSubmatch(s); m != nil {
		return "spotify:" + m[1] + ":" + m[2]
	}
	return s
}

// CanonicalPlaylist is a playlist reference as the hash sees it: a URI or
// URL becomes the bare ID, and a name is trimmed.
func CanonicalPlaylist(s string) string {
	if m := listURIRe.FindStringSubmatch(s); m != nil {
		return m[1]
	}
	if m := listURLRe.FindStringSubmatch(s); m != nil {
		return m[1]
	}
	return strings.TrimSpace(s)
}

// Parse reads a plan file. A refused plan returns an *InvalidError listing
// every problem; warnings of an accepted plan are in Plan.Warnings.
func Parse(data []byte) (*Plan, error) {
	root, err := jsontree.Parse(data)
	if err != nil {
		se := err.(*jsontree.SyntaxError)
		return nil, &InvalidError{PhasesRun: []string{"syntax"}, Problems: []Problem{{Code: "json_syntax", Severity: "error",
			Message: "not a plan file: " + se.Msg, Line: se.Line, Column: se.Column, Phase: "syntax", Details: map[string]any{},
			Fix: "spindle plan check --help"}}}
	}
	v := &validator{plan: &Plan{offsets: map[string]int{}, data: data}}
	v.index(root, "")
	v.top(root)
	if len(v.probs) > 0 {
		Sort(v.probs)
		return nil, &InvalidError{Problems: v.probs, PhasesRun: []string{"syntax", "schema"}}
	}
	return v.plan, nil
}

type validator struct {
	plan  *Plan
	probs []Problem
}

func (v *validator) index(n *jsontree.Node, ptr string) {
	v.plan.offsets[ptr] = n.Off
	for _, m := range n.Members {
		v.index(m.Val, ptr+"/"+escape(m.Key))
	}
	for i, it := range n.Items {
		v.index(it, ptr+"/"+strconv.Itoa(i))
	}
}

func escape(key string) string {
	return strings.ReplaceAll(strings.ReplaceAll(key, "~", "~0"), "/", "~1")
}

func (v *validator) add(code, ptr, msg string, n *jsontree.Node, details map[string]any) {
	p := v.plan.NewProblem(code, "schema", ptr, msg)
	if n != nil {
		p.Value = n.Value()
	}
	if details != nil {
		p.Details = details
	}
	if code == "unknown_field" || code == "missing_field" || code == "invalid_type" || code == "invalid_value" {
		p.Fix = "spindle plan check --help"
	}
	v.probs = append(v.probs, p)
}

// is checks n's type; want is a JSON Schema type ("integer" for numbers
// without a fraction).
func (v *validator) is(n *jsontree.Node, ptr, want string) bool {
	got := n.TypeName()
	if got == want || (want == "number" && got == "integer") {
		return true
	}
	v.add("invalid_type", ptr, fmt.Sprintf("%s must be %s, not %s", label(ptr), article(want), got), n,
		map[string]any{"expected": want, "got": got})
	return false
}

// closed reports keys of an object outside allowed.
func (v *validator) closed(n *jsontree.Node, ptr string, allowed []string) {
	for _, m := range n.Members {
		if !slices.Contains(allowed, m.Key) {
			v.add("unknown_field", ptr+"/"+escape(m.Key), fmt.Sprintf("unknown key %q (allowed: %s)", m.Key, strings.Join(allowed, ", ")),
				m.Val, map[string]any{"allowed": allowed})
		}
	}
}

func (v *validator) required(n *jsontree.Node, ptr string, keys ...string) bool {
	ok := true
	for _, k := range keys {
		if n.Get(k) == nil {
			where := label(ptr)
			v.add("missing_field", ptr, fmt.Sprintf("%s needs %q", where, k), nil, map[string]any{"field": k})
			ok = false
		}
	}
	return ok
}

func (v *validator) str(n *jsontree.Node, ptr string) (*string, bool) {
	if n == nil || !v.is(n, ptr, "string") {
		return nil, false
	}
	s := n.Str
	return &s, true
}

func (v *validator) nonBlankStr(n *jsontree.Node, ptr, what string) (string, bool) {
	s, ok := v.str(n, ptr)
	if !ok {
		return "", false
	}
	if !nonBlank.MatchString(*s) {
		v.add("invalid_value", ptr, what+" must not be blank", n, map[string]any{"keyword": "pattern"})
		return "", false
	}
	return *s, true
}

func (v *validator) boolean(n *jsontree.Node, ptr string) (bool, bool) {
	if n == nil || !v.is(n, ptr, "boolean") {
		return false, false
	}
	return n.Bool, true
}

func (v *validator) intMin(n *jsontree.Node, ptr string, minimum int) (int, bool) {
	if !v.is(n, ptr, "integer") {
		return 0, false
	}
	i, _ := n.Integer()
	if i < minimum {
		v.add("invalid_value", ptr, fmt.Sprintf("%s must be %d or more", label(ptr), minimum), n, map[string]any{"keyword": "minimum"})
		return 0, false
	}
	return i, true
}

func (v *validator) top(root *jsontree.Node) {
	if !v.is(root, "", "object") {
		return
	}
	p := v.plan
	v.closed(root, "", []string{"$schema", "version", "description", "undoes", "ops"})
	if n := root.Get("$schema"); n != nil {
		v.str(n, "/$schema")
	}
	switch n := root.Get("version"); {
	case n == nil:
		p.VersionMissing = true
		w := p.NewProblem("plan_version_missing", "schema", "", `the plan has no "version"; it is read as version 1. Add "version": 1`)
		w.Severity = "warning"
		p.Warnings = append(p.Warnings, w)
	case v.is(n, "/version", "integer"):
		if i, _ := n.Integer(); i != Version {
			v.add("version_unsupported", "/version", fmt.Sprintf("plan version %d is not supported; this spindle reads version %d", i, Version),
				n, map[string]any{"supported": []int{Version}})
		}
	}
	if n := root.Get("description"); n != nil {
		p.Description, _ = v.str(n, "/description")
	}
	if n := root.Get("undoes"); n != nil {
		v.undoes(n)
	}
	n := root.Get("ops")
	if n == nil {
		v.required(root, "", "ops")
		return
	}
	if !v.is(n, "/ops", "array") {
		return
	}
	if len(n.Items) == 0 {
		v.add("invalid_value", "/ops", "ops is empty; a plan needs at least one op", n, map[string]any{"keyword": "minItems"})
	}
	for i, it := range n.Items {
		p.Ops = append(p.Ops, v.op(it, fmt.Sprintf("/ops/%d", i)))
	}
}

func (v *validator) undoes(n *jsontree.Node) {
	const ptr = "/undoes"
	if !v.is(n, ptr, "object") {
		return
	}
	v.closed(n, ptr, []string{"apply_id", "playlists", "later_applies"})
	if !v.required(n, ptr, "apply_id", "playlists", "later_applies") {
		return
	}
	u := &Undoes{Playlists: []string{}, LaterApplies: []int64{}}
	ok := true
	if id, good := v.intMin(n.Get("apply_id"), ptr+"/apply_id", 1); good {
		u.ApplyID = int64(id)
	} else {
		ok = false
	}
	if ls := n.Get("playlists"); v.is(ls, ptr+"/playlists", "array") {
		for i, it := range ls.Items {
			if s, good := v.nonBlankStr(it, fmt.Sprintf("%s/playlists/%d", ptr, i), "a playlist reference"); good {
				u.Playlists = append(u.Playlists, CanonicalPlaylist(s))
			} else {
				ok = false
			}
		}
	} else {
		ok = false
	}
	if ls := n.Get("later_applies"); v.is(ls, ptr+"/later_applies", "array") {
		for i, it := range ls.Items {
			if id, good := v.intMin(it, fmt.Sprintf("%s/later_applies/%d", ptr, i), 1); good {
				u.LaterApplies = append(u.LaterApplies, int64(id))
			} else {
				ok = false
			}
		}
	} else {
		ok = false
	}
	if ok {
		v.plan.Undoes = u
	}
}

func (v *validator) op(n *jsontree.Node, ptr string) Op {
	var o Op
	if !v.is(n, ptr, "object") {
		return o
	}
	opN := n.Get("op")
	if opN == nil {
		v.required(n, ptr, "op")
		return o
	}
	s, ok := v.str(opN, ptr+"/op")
	if !ok {
		return o
	}
	keys, known := opKeys[*s]
	if !known {
		v.add("invalid_value", ptr+"/op", fmt.Sprintf("unknown op %q (ops: %s)", *s, strings.Join(OpNames, ", ")), opN,
			map[string]any{"keyword": "enum", "allowed": OpNames})
		return o
	}
	o.Op = *s
	v.closed(n, ptr, append([]string{"op", "why"}, keys...))
	if w := n.Get("why"); w != nil {
		o.Why, _ = v.str(w, ptr+"/why")
	}
	switch o.Op {
	case "create":
		if v.required(n, ptr, "name") {
			o.Name, _ = v.nonBlankStr(n.Get("name"), ptr+"/name", "a playlist name")
		}
	case "rename":
		if n.Get("name") == nil && n.Get("description") == nil {
			v.add("rename_without_change", ptr, "rename needs a name, a description, or both", nil, nil)
		}
		if nm := n.Get("name"); nm != nil {
			o.Name, _ = v.nonBlankStr(nm, ptr+"/name", "a playlist name")
		}
	case "delete", "restore":
		one, many := n.Get("playlist"), n.Get("playlists")
		switch {
		case one != nil && many != nil:
			v.add("invalid_value", ptr, o.Op+` takes "playlist" (one) or "playlists" (a list), not both`, nil, map[string]any{"keyword": "oneOf"})
		case one == nil && many == nil:
			v.add("missing_field", ptr, o.Op+` needs "playlist" or "playlists"`, nil, map[string]any{"field": "playlist"})
		}
		if many != nil {
			o.Playlists = v.playlistList(many, ptr+"/playlists")
		}
	default:
		v.required(n, ptr, "playlist", "tracks")
	}
	if pl := n.Get("playlist"); pl != nil {
		o.Playlist, _ = v.nonBlankStr(pl, ptr+"/playlist", "a playlist reference")
	}
	if d := n.Get("description"); d != nil {
		o.Description, _ = v.str(d, ptr+"/description")
	}
	if pb := n.Get("public"); pb != nil {
		if b, ok := v.boolean(pb, ptr+"/public"); ok {
			o.Public = &b
		}
	}
	if b := n.Get("allow_duplicates"); b != nil {
		o.AllowDuplicates, _ = v.boolean(b, ptr+"/allow_duplicates")
	}
	if b := n.Get("all_copies"); b != nil {
		o.AllCopies, _ = v.boolean(b, ptr+"/all_copies")
	}
	if pos := n.Get("position"); pos != nil {
		if i, ok := v.intMin(pos, ptr+"/position", 0); ok {
			o.Position = &i
		}
	}
	if t := n.Get("tracks"); t != nil {
		o.Tracks, o.TrackWhy = v.tracks(t, ptr+"/tracks", o.Op == "add" || o.Op == "remove")
	}
	return o
}

func (v *validator) playlistList(n *jsontree.Node, ptr string) []string {
	if !v.is(n, ptr, "array") {
		return nil
	}
	if len(n.Items) == 0 {
		v.add("invalid_value", ptr, "playlists is empty; list at least one", n, map[string]any{"keyword": "minItems"})
	}
	out := []string{}
	first := map[string]int{}
	for i, it := range n.Items {
		at := fmt.Sprintf("%s/%d", ptr, i)
		s, ok := v.nonBlankStr(it, at, "a playlist reference")
		if !ok {
			continue
		}
		if j, dup := first[s]; dup {
			p := v.plan.NewProblem("duplicate_playlist", "schema", at, fmt.Sprintf("%q is listed twice", s))
			p.Value, p.Related = s, []string{fmt.Sprintf("%s/%d", ptr, j)}
			v.probs = append(v.probs, p)
			continue
		}
		first[s] = i
		out = append(out, s)
	}
	return out
}

func (v *validator) tracks(n *jsontree.Node, ptr string, nonEmpty bool) ([]string, []*string) {
	if !v.is(n, ptr, "array") {
		return nil, nil
	}
	if nonEmpty && len(n.Items) == 0 {
		v.add("invalid_value", ptr, "tracks is empty; list at least one", n, map[string]any{"keyword": "minItems"})
	}
	uris, whys := []string{}, []*string{}
	for i, it := range n.Items {
		at := fmt.Sprintf("%s/%d", ptr, i)
		uriN, why := it, (*string)(nil)
		uriPtr := at
		if it.Kind == jsontree.Object {
			v.closed(it, at, []string{"uri", "why"})
			if !v.required(it, at, "uri") {
				continue
			}
			if w := it.Get("why"); w != nil {
				why, _ = v.str(w, at+"/why")
			}
			uriN, uriPtr = it.Get("uri"), at+"/uri"
		} else if it.Kind != jsontree.String {
			v.add("invalid_type", at, "a track must be a URI string or {\"uri\": ..., \"why\": ...}", it,
				map[string]any{"expected": "string", "got": it.TypeName()})
			continue
		}
		s, ok := v.str(uriN, uriPtr)
		if !ok {
			continue
		}
		if !trackRe.MatchString(*s) {
			p := v.plan.NewProblem("invalid_uri", "schema", uriPtr,
				fmt.Sprintf("%q is not a track URI (spotify:track:<22-character ID>), local file URI or open.spotify.com track URL", *s))
			p.Value, p.Fix = *s, `spindle resolve "<artist> - <title>"`
			v.probs = append(v.probs, p)
			continue
		}
		uris, whys = append(uris, CanonicalTrack(*s)), append(whys, why)
	}
	return uris, whys
}

func label(ptr string) string {
	if ptr == "" {
		return "the plan"
	}
	return ptr
}

func article(t string) string {
	if strings.ContainsRune("aeiou", rune(t[0])) {
		return "an " + t
	}
	return "a " + t
}
