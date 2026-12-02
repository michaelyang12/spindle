// Package plan checks and applies playlist plan files: JSON lists of create,
// add, remove, reorder and rename operations on managed playlists.
package plan

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/michaelyang12/spindle/internal/spotify"
	"github.com/michaelyang12/spindle/internal/store"
	"github.com/michaelyang12/spindle/internal/syncer"
)

// Plan is a list of playlist changes, applied in order.
type Plan struct {
	Description string `json:"description,omitempty"`
	Ops         []Op   `json:"ops"`
}

// Op is one change. Playlist is a playlist ID, URI or URL, or the name of
// a managed playlist (or of one an earlier op creates or renames).
type Op struct {
	Op          string   `json:"op"`
	Playlist    string   `json:"playlist,omitempty"`
	Name        string   `json:"name,omitempty"`
	Description *string  `json:"description,omitempty"`
	Public      *bool    `json:"public,omitempty"`
	Tracks      []string `json:"tracks,omitempty"`
	Position    *int     `json:"position,omitempty"`
	// AllowDuplicates lets add put in tracks the playlist already has.
	AllowDuplicates bool `json:"allow_duplicates,omitempty"`
}

// OpNames are the operations a plan may contain.
var OpNames = []string{"create", "add", "remove", "reorder", "rename"}

// fields lists the fields each op takes besides op.
var fields = map[string][]string{
	"create":  {"name", "description", "public"},
	"add":     {"playlist", "tracks", "position", "allow_duplicates"},
	"remove":  {"playlist", "tracks"},
	"reorder": {"playlist", "tracks"},
	"rename":  {"playlist", "name", "description"},
}

func (o Op) present() []string {
	var f []string
	if o.Playlist != "" {
		f = append(f, "playlist")
	}
	if o.Name != "" {
		f = append(f, "name")
	}
	if o.Description != nil {
		f = append(f, "description")
	}
	if o.Public != nil {
		f = append(f, "public")
	}
	if o.Tracks != nil {
		f = append(f, "tracks")
	}
	if o.Position != nil {
		f = append(f, "position")
	}
	if o.AllowDuplicates {
		f = append(f, "allow_duplicates")
	}
	return f
}

// Problem is one thing wrong with a plan; Op is 1-based, 0 for the whole
// plan.
type Problem struct {
	Op      int
	Kind    string
	Message string
	Fix     string
}

func (p Problem) Where() string {
	if p.Op == 0 {
		return "plan"
	}
	if p.Kind == "" {
		return "op " + strconv.Itoa(p.Op)
	}
	return fmt.Sprintf("op %d (%s)", p.Op, p.Kind)
}

// InvalidPlanError lists everything wrong with a plan; nothing was changed.
type InvalidPlanError struct{ Problems []Problem }

func (e *InvalidPlanError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "the plan has %d problem(s)", len(e.Problems))
	for _, p := range e.Problems {
		b.WriteString("\n  " + p.Where() + ": " + p.Message)
	}
	return b.String()
}

// StateError means a plan cannot run as checked: it was never checked, it
// was already applied, or a playlist changed since. Fix is the command
// that resolves it.
type StateError struct {
	Msg  string
	Fix  string
	Note string
}

func (e *StateError) Error() string { return e.Msg }

// Parse reads a plan strictly: unknown fields, trailing data and unknown ops
// are problems.
func Parse(data []byte) (*Plan, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var p Plan
	err := dec.Decode(&p)
	if err == nil && dec.More() {
		err = errors.New("more than one JSON value")
	}
	if err != nil {
		return nil, &InvalidPlanError{[]Problem{{Message: "not a plan file: " + err.Error() +
			`; expected {"description": "...", "ops": [{"op": "add", "playlist": "...", "tracks": ["spotify:track:..."]}]}`, Fix: "spindle plan check --help"}}}
	}
	var probs []Problem
	if len(p.Ops) == 0 {
		probs = append(probs, Problem{Message: "no ops", Fix: "spindle plan check --help"})
	}
	for i, o := range p.Ops {
		allowed, ok := fields[o.Op]
		if !ok {
			probs = append(probs, Problem{Op: i + 1, Message: fmt.Sprintf("unknown op %q (ops: %s)", o.Op, strings.Join(OpNames, ", "))})
			continue
		}
		for _, f := range o.present() {
			if !slices.Contains(allowed, f) {
				probs = append(probs, Problem{Op: i + 1, Kind: o.Op, Message: fmt.Sprintf("%s does not take %q (it takes %s)", o.Op, f, strings.Join(allowed, ", "))})
			}
		}
	}
	if len(probs) > 0 {
		return nil, &InvalidPlanError{probs}
	}
	return &p, nil
}

// Hash identifies a plan's content: SHA-256 of its canonical JSON, so
// formatting changes keep the hash.
func (p *Plan) Hash() string {
	sum := sha256.Sum256([]byte(p.Canonical()))
	return hex.EncodeToString(sum[:])
}

func (p *Plan) Canonical() string {
	b, _ := json.Marshal(p)
	return string(b)
}

// Before is a playlist as the plan found it.
type Before struct {
	Snapshot    string `json:"snapshot"`
	Name        string `json:"name"`
	Description string `json:"description"`
}

// Request is one Spotify write. Playlist is a playlist ID, or "new:N" for
// the playlist op N creates.
type Request struct {
	Kind        string   `json:"kind"`
	Playlist    string   `json:"playlist"`
	URIs        []string `json:"uris,omitempty"`
	Position    *int     `json:"position,omitempty"`
	Move        *Move    `json:"move,omitempty"`
	Name        *string  `json:"name,omitempty"`
	Description *string  `json:"description,omitempty"`
	Public      bool     `json:"public,omitempty"`
}

// State is what a check hands to apply, kept in plan_log.
type State struct {
	Before   map[string]Before   `json:"before"`
	Requests []Request           `json:"requests"`
	Expected map[string][]string `json:"expected"`
	Names    map[string]string   `json:"names"`
	Created  map[string]string   `json:"created"`
	Current  map[string]string   `json:"current"`
}

// Entry is a track in a plan's diff.
type Entry struct {
	Position int    `json:"position"`
	URI      string `json:"uri"`
	Name     string `json:"name"`
	Artists  string `json:"artists"`
}

// PlaylistChange is what a plan does to one playlist. Added positions are
// in the result, removed ones in the playlist as it was.
type PlaylistChange struct {
	ID          string  `json:"id"`
	Name        string  `json:"name"`
	New         bool    `json:"new"`
	Public      *bool   `json:"public,omitempty"`
	RenamedFrom string  `json:"renamed_from,omitempty"`
	Description *string `json:"description,omitempty"`
	Before      int     `json:"before"`
	After       int     `json:"after"`
	Added       []Entry `json:"added"`
	Removed     []Entry `json:"removed"`
	Moves       int     `json:"moves"`
	Requests    int     `json:"requests"`
}

// Checked is a plan that passed its check.
type Checked struct {
	File        string           `json:"file"`
	Hash        string           `json:"plan_hash"`
	CheckID     int64            `json:"check_id"`
	Description string           `json:"description,omitempty"`
	Playlists   []PlaylistChange `json:"playlists"`
	Requests    int              `json:"requests"`
	Warnings    []string         `json:"warnings"`
}

// MaxLookups caps Spotify track lookups for one check (tracks in add ops
// that are not stored locally).
const MaxLookups = 100

type item struct {
	uri  string
	orig int
}

type target struct {
	key, id     string
	isNew       bool
	name        string
	public      *bool
	before      Before
	start       []store.StoredItem
	items       []item
	renamedFrom string
	description *string
	moves       int
	reqs        int
	// missing counts entries without an item, which shift positions.
	missing int
}

type checker struct {
	db      *store.DB
	api     *spotify.Client
	plan    *Plan
	keys    []string
	targets map[string]*target
	order   []string
	info    map[string][2]string
	probs   []Problem
	warns   []string
	reqs    []Request
	lookups int
}

func (c *checker) problem(i int, msg, fix string) {
	c.probs = append(c.probs, Problem{Op: i + 1, Kind: c.plan.Ops[i].Op, Message: msg, Fix: fix})
}

// Check validates a plan against the current state of its playlists (each
// refreshed from Spotify), simulates it, and records the check in plan_log.
// Problems come back together in an *InvalidPlanError.
func Check(ctx context.Context, db *store.DB, api *spotify.Client, file string, p *Plan) (*Checked, error) {
	c := &checker{db: db, api: api, plan: p, targets: map[string]*target{}, info: map[string][2]string{}}
	// Ops on playlists that did not resolve are skipped, so the rest are
	// still checked and every problem is reported at once.
	if err := c.resolve(ctx); err != nil {
		return nil, err
	}
	for _, key := range c.order {
		t := c.targets[key]
		if t.isNew {
			continue
		}
		meta, err := syncer.RefreshPlaylist(ctx, db, api, t.id, "check")
		if err != nil {
			return nil, err
		}
		if t.start, err = store.SnapshotItems(ctx, db, t.id, meta.SnapshotID); err != nil {
			return nil, err
		}
		if t.missing, err = store.MissingItems(ctx, db, t.id, meta.SnapshotID); err != nil {
			return nil, err
		}
		t.name, t.before = meta.Name, Before{Snapshot: meta.SnapshotID, Name: meta.Name, Description: meta.Description}
		for i, it := range t.start {
			t.items = append(t.items, item{it.URI, i})
			c.info[it.URI] = [2]string{it.Name, it.Artists}
		}
	}
	if err := c.lookupTracks(ctx); err != nil {
		return nil, err
	}
	for i, o := range p.Ops {
		if err := c.simulate(ctx, i, o); err != nil {
			return nil, err
		}
	}
	if len(c.probs) > 0 {
		slices.SortStableFunc(c.probs, func(a, b Problem) int { return a.Op - b.Op })
		return nil, &InvalidPlanError{c.probs}
	}
	return c.record(ctx, file)
}

// resolve maps every op to its playlist, without touching Spotify.
func (c *checker) resolve(ctx context.Context) error {
	planNames := map[string]string{}
	for i, o := range c.plan.Ops {
		if o.Op == "create" {
			key := "new:" + strconv.Itoa(i+1)
			switch {
			case strings.TrimSpace(o.Name) == "":
				c.problem(i, "create needs a name", "")
			case planNames[store.Fold(o.Name)] != "":
				c.problem(i, fmt.Sprintf("another op already names a playlist %q", o.Name), "")
			default:
				existing, err := store.PlaylistsNamed(ctx, c.db, o.Name)
				if err != nil {
					return err
				}
				if len(existing) > 0 {
					c.problem(i, fmt.Sprintf("you already have a playlist named %q (%s); pick another name, or add to it by ID", o.Name, existing[0].ID), "spindle playlist ls")
				}
			}
			planNames[store.Fold(o.Name)] = key
			c.keys = append(c.keys, key)
			c.add(&target{key: key, isNew: true, name: o.Name, public: o.Public, description: o.Description})
			continue
		}
		key, err := c.resolveRef(ctx, i, o.Playlist, planNames)
		if err != nil {
			return err
		}
		c.keys = append(c.keys, key)
		if o.Op == "rename" && o.Name != "" && key != "" {
			planNames[store.Fold(o.Name)] = key
		}
	}
	return nil
}

func (c *checker) add(t *target) {
	if _, ok := c.targets[t.key]; !ok {
		c.targets[t.key] = t
		c.order = append(c.order, t.key)
	}
}

func (c *checker) resolveRef(ctx context.Context, i int, ref string, planNames map[string]string) (string, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		c.problem(i, "playlist is required (an ID, URI, URL, or the name of a managed playlist)", "spindle playlist ls --managed")
		return "", nil
	}
	if key := planNames[store.Fold(ref)]; key != "" {
		return key, nil
	}
	var p store.PlaylistInfo
	if id, ok := store.ParseRef("playlist", ref); ok {
		info, err := store.GetPlaylistInfo(ctx, c.db, id)
		var nf *store.NotFoundError
		if errors.As(err, &nf) {
			c.problem(i, fmt.Sprintf("%s is not one of your stored playlists (only your own playlists are synced)", ref), "spindle playlist ls")
			return "", nil
		}
		if err != nil {
			return "", err
		}
		if info.RemovedAt != "" {
			c.problem(i, fmt.Sprintf("%s (%s) is no longer in your library", info.Name, info.ID), "spindle playlist ls")
			return "", nil
		}
		p = info
	} else {
		named, err := store.PlaylistsNamed(ctx, c.db, ref)
		if err != nil {
			return "", err
		}
		var managed []store.PlaylistInfo
		for _, n := range named {
			if n.Managed {
				managed = append(managed, n)
			}
		}
		switch {
		case len(managed) == 1:
			p = managed[0]
		case len(managed) > 1:
			ids := make([]string, len(managed))
			for j, m := range managed {
				ids[j] = m.ID
			}
			c.problem(i, fmt.Sprintf("%d managed playlists are named %q (%s); give the ID", len(managed), ref, strings.Join(ids, ", ")), "")
			return "", nil
		case len(named) > 0:
			p = named[0]
		default:
			c.problem(i, fmt.Sprintf("no playlist of yours is named %q", ref), "spindle playlist ls")
			return "", nil
		}
	}
	if !p.Managed {
		c.problem(i, fmt.Sprintf("%s (%s) is not managed, so spindle may not change it", p.Name, p.ID), "spindle playlist manage "+p.ID)
		return "", nil
	}
	c.add(&target{key: p.ID, id: p.ID, name: p.Name})
	return p.ID, nil
}

// TrackURI normalizes a track reference: a track or episode URI, a local
// file URI, or an open.spotify.com track or episode URL.
func TrackURI(s string) (string, bool) {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "spotify:local:") {
		return s, true
	}
	for _, kind := range []string{"track", "episode"} {
		if !strings.HasPrefix(s, "spotify:") && !strings.Contains(s, "spotify.com/") {
			break
		}
		if id, ok := store.ParseRef(kind, s); ok && len(id) == 22 {
			return "spotify:" + kind + ":" + id, true
		}
	}
	return "", false
}

func (c *checker) uris(i int, refs []string) ([]string, bool) {
	ok := true
	out := make([]string, 0, len(refs))
	for _, r := range refs {
		u, valid := TrackURI(r)
		if !valid {
			c.problem(i, fmt.Sprintf("%q is not a track URI (spotify:track:<22-character ID>) or open.spotify.com track URL", r), "spindle resolve \"<artist> - <title>\"")
			ok = false
			continue
		}
		out = append(out, u)
	}
	return out, ok
}

// lookupTracks finds names for tracks the add ops bring in, from the local
// database or, for tracks not stored, from Spotify (at most MaxLookups).
func (c *checker) lookupTracks(ctx context.Context) error {
	var remote []string
	for _, o := range c.plan.Ops {
		if o.Op != "add" {
			continue
		}
		for _, r := range o.Tracks {
			u, ok := TrackURI(r)
			if !ok || c.info[u] != [2]string{} {
				continue
			}
			kind, id, _ := spotify.ParseURI(u)
			if kind != "track" {
				c.info[u] = [2]string{u, ""}
				continue
			}
			name, artists, found, err := store.TrackBrief(ctx, c.db, id)
			if err != nil {
				return err
			}
			if found {
				c.info[u] = [2]string{name, artists}
			} else if !slices.Contains(remote, id) {
				remote = append(remote, id)
			}
		}
	}
	if len(remote) > MaxLookups {
		c.probs = append(c.probs, Problem{Message: fmt.Sprintf("%d tracks are not stored locally and would each need a Spotify lookup; split the plan so one check looks up at most %d", len(remote), MaxLookups)})
		return nil
	}
	for _, id := range remote {
		t, err := c.api.Track(ctx, id)
		c.lookups++
		if spotify.IsNotFound(err) {
			c.info[spotify.TrackURI(id)] = [2]string{"", "missing"}
			continue
		}
		if err != nil {
			return err
		}
		names := make([]string, len(t.Artists))
		for j, a := range t.Artists {
			names[j] = a.Name
		}
		c.info[spotify.TrackURI(id)] = [2]string{t.Name, strings.Join(names, ", ")}
	}
	return nil
}

func (c *checker) label(u string) string {
	in := c.info[u]
	if in[0] == "" {
		return u
	}
	if in[1] == "" {
		return in[0]
	}
	return in[1] + " - " + in[0]
}

func (c *checker) entry(pos int, u string) Entry {
	in := c.info[u]
	return Entry{Position: pos, URI: u, Name: in[0], Artists: in[1]}
}

func (c *checker) request(t *target, r Request) {
	r.Playlist = t.key
	c.reqs = append(c.reqs, r)
	t.reqs++
}

func positions(items []item, u string) []int {
	var out []int
	for i, it := range items {
		if it.uri == u {
			out = append(out, i)
		}
	}
	return out
}

func (c *checker) simulate(_ context.Context, i int, o Op) error {
	t := c.targets[c.keys[i]]
	if t == nil {
		return nil
	}
	switch o.Op {
	case "create":
		desc := ""
		if o.Description != nil {
			desc = *o.Description
		}
		name := o.Name
		c.request(t, Request{Kind: "create", Name: &name, Description: &desc, Public: o.Public != nil && *o.Public})

	case "add":
		uris, ok := c.uris(i, o.Tracks)
		if len(o.Tracks) == 0 {
			c.problem(i, "add needs tracks", "")
			return nil
		}
		seen := map[string]bool{}
		for _, u := range uris {
			switch {
			case strings.HasPrefix(u, "spotify:local:"):
				c.problem(i, fmt.Sprintf("%s is a local file; the Web API cannot add local files", u), "")
				ok = false
			case c.info[u][1] == "missing":
				c.problem(i, fmt.Sprintf("Spotify has no track %s", u), "spindle resolve \"<artist> - <title>\"")
				ok = false
			case !o.AllowDuplicates && seen[u]:
				c.problem(i, fmt.Sprintf("%s is listed twice", c.label(u)), "")
				ok = false
			case !o.AllowDuplicates && len(positions(t.items, u)) > 0:
				c.problem(i, fmt.Sprintf("%s is already in %s (position %d); set \"allow_duplicates\": true to add another copy", c.label(u), t.name, positions(t.items, u)[0]+1), "")
				ok = false
			}
			seen[u] = true
		}
		pos := len(t.items)
		if o.Position != nil && t.missing > 0 {
			c.problem(i, fmt.Sprintf("%s has %d unavailable entries that shift positions; add without position (appends), or remove them in Spotify first", t.name, t.missing), "")
			return nil
		}
		if o.Position != nil {
			if *o.Position < 0 || *o.Position > len(t.items) {
				c.problem(i, fmt.Sprintf("position %d is outside 0..%d (the playlist's length at this op)", *o.Position, len(t.items)), "")
				return nil
			}
			pos = *o.Position
		}
		if !ok {
			return nil
		}
		for start := 0; start < len(uris); start += spotify.MaxItemsPerWrite {
			chunk := uris[start:min(start+spotify.MaxItemsPerWrite, len(uris))]
			r := Request{Kind: "add", URIs: chunk}
			if o.Position != nil {
				at := pos + start
				r.Position = &at
			}
			c.request(t, r)
		}
		added := make([]item, len(uris))
		for j, u := range uris {
			added[j] = item{u, -1}
		}
		t.items = slices.Insert(t.items, pos, added...)

	case "remove":
		uris, ok := c.uris(i, o.Tracks)
		if len(o.Tracks) == 0 {
			c.problem(i, "remove needs tracks", "")
			return nil
		}
		var drop []string
		for _, u := range uris {
			if slices.Contains(drop, u) {
				continue
			}
			n := len(positions(t.items, u))
			switch {
			case n == 0:
				c.problem(i, fmt.Sprintf("%s is not in %s", c.label(u), t.name), "spindle show playlist "+store.ShellQuote(t.name))
				ok = false
			case n > 1:
				c.warns = append(c.warns, fmt.Sprintf("op %d: %s is in %s %d times; remove takes out every copy", i+1, c.label(u), t.name, n))
			}
			drop = append(drop, u)
		}
		if !ok {
			return nil
		}
		for start := 0; start < len(drop); start += spotify.MaxItemsPerWrite {
			c.request(t, Request{Kind: "remove", URIs: drop[start:min(start+spotify.MaxItemsPerWrite, len(drop))]})
		}
		t.items = slices.DeleteFunc(t.items, func(it item) bool { return slices.Contains(drop, it.uri) })

	case "reorder":
		uris, ok := c.uris(i, o.Tracks)
		if !ok {
			return nil
		}
		if t.missing > 0 {
			c.problem(i, fmt.Sprintf("%s has %d unavailable entries that shift positions, so it cannot be reordered safely; remove them in Spotify first", t.name, t.missing), "")
			return nil
		}
		cur := make([]string, len(t.items))
		for j, it := range t.items {
			cur[j] = it.uri
		}
		ids, missing, extra := Identities(cur, uris)
		if len(missing) > 0 || len(extra) > 0 {
			msg := fmt.Sprintf("reorder must list every entry of %s exactly once (%d entries at this op, %d listed)", t.name, len(cur), len(uris))
			if len(missing) > 0 {
				msg += "; missing: " + c.labels(missing)
			}
			if len(extra) > 0 {
				msg += "; not in the playlist (or listed too often): " + c.labels(extra)
			}
			c.problem(i, msg, "spindle show playlist "+store.ShellQuote(t.name)+" --limit 0 --json")
			return nil
		}
		identity := make([]int, len(cur))
		for j := range identity {
			identity[j] = j
		}
		moves := Moves(identity, ids)
		if len(moves) == 0 {
			c.warns = append(c.warns, fmt.Sprintf("op %d: %s is already in that order", i+1, t.name))
		}
		for _, m := range moves {
			c.request(t, Request{Kind: "move", Move: &m})
			t.items = ApplyMove(t.items, m)
		}
		t.moves += len(moves)

	case "rename":
		if t.isNew {
			c.problem(i, "set the name and description in the create op instead", "")
			return nil
		}
		if o.Name == "" && o.Description == nil {
			c.problem(i, "rename needs a name, a description, or both", "")
			return nil
		}
		r := Request{Kind: "details", Description: o.Description}
		if o.Name != "" {
			name := o.Name
			r.Name = &name
			if t.renamedFrom == "" {
				t.renamedFrom = t.name
			}
			t.name = name
		}
		if o.Description != nil {
			t.description = o.Description
		}
		c.request(t, r)
	}
	return nil
}

func (c *checker) labels(uris []string) string {
	const show = 5
	var out []string
	for _, u := range uris[:min(len(uris), show)] {
		out = append(out, c.label(u))
	}
	if len(uris) > show {
		out = append(out, fmt.Sprintf("and %d more", len(uris)-show))
	}
	return strings.Join(out, "; ")
}

// record builds the diff and stores the check.
func (c *checker) record(ctx context.Context, file string) (*Checked, error) {
	st := State{Before: map[string]Before{}, Requests: c.reqs, Expected: map[string][]string{}, Names: map[string]string{},
		Created: map[string]string{}, Current: map[string]string{}}
	out := &Checked{File: file, Hash: c.plan.Hash(), Description: c.plan.Description, Requests: len(c.reqs), Warnings: c.warns, Playlists: []PlaylistChange{}}
	if out.Warnings == nil {
		out.Warnings = []string{}
	}
	for _, key := range c.order {
		t := c.targets[key]
		pc := PlaylistChange{ID: t.id, Name: t.name, New: t.isNew, RenamedFrom: t.renamedFrom, Description: t.description,
			Before: len(t.start), After: len(t.items), Added: []Entry{}, Removed: []Entry{}, Moves: t.moves, Requests: t.reqs}
		if t.isNew {
			pc.Public = t.public
			if pc.Public == nil {
				f := false
				pc.Public = &f
			}
		} else {
			st.Before[t.id] = t.before
		}
		kept := map[int]bool{}
		uris := make([]string, len(t.items))
		for j, it := range t.items {
			uris[j] = it.uri
			if it.orig < 0 {
				pc.Added = append(pc.Added, c.entry(j, it.uri))
			} else {
				kept[it.orig] = true
			}
		}
		for j, it := range t.start {
			if !kept[j] {
				c.info[it.URI] = [2]string{it.Name, it.Artists}
				pc.Removed = append(pc.Removed, c.entry(j, it.URI))
			}
		}
		st.Expected[key], st.Names[key] = uris, t.name
		out.Playlists = append(out.Playlists, pc)
	}
	if len(c.reqs) == 0 {
		out.Warnings = append(out.Warnings, "the plan changes nothing")
	}
	state, err := json.Marshal(st)
	if err != nil {
		return nil, err
	}
	out.CheckID, err = store.InsertPlanLog(ctx, c.db, &store.PlanLog{Action: "check", Hash: out.Hash, Plan: c.plan.Canonical(), File: file,
		Status: "ok", State: string(state), Total: len(c.reqs)})
	return out, err
}
