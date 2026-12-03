// Package plan checks and applies playlist plan files: JSON lists of create,
// add, remove, reorder, set, rename, delete and restore operations on
// managed playlists.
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
// Playlists lists several, for a delete of many at once.
type Op struct {
	Op          string   `json:"op"`
	Playlist    string   `json:"playlist,omitempty"`
	Playlists   []string `json:"playlists,omitempty"`
	Name        string   `json:"name,omitempty"`
	Description *string  `json:"description,omitempty"`
	Public      *bool    `json:"public,omitempty"`
	// Tracks keeps an empty list: set to [] empties a playlist.
	Tracks   []string `json:"tracks,omitzero"`
	Position *int     `json:"position,omitempty"`
	// AllowDuplicates lets add put in tracks the playlist already has.
	AllowDuplicates bool `json:"allow_duplicates,omitempty"`
	// AllCopies confirms removing a track the playlist has more than once.
	AllCopies bool `json:"all_copies,omitempty"`
}

// OpNames are the operations a plan may contain.
var OpNames = []string{"create", "add", "remove", "reorder", "set", "rename", "delete", "restore"}

// fields lists the fields each op takes besides op.
var fields = map[string][]string{
	"create":  {"name", "description", "public", "tracks"},
	"add":     {"playlist", "tracks", "position", "allow_duplicates"},
	"remove":  {"playlist", "tracks", "all_copies"},
	"reorder": {"playlist", "tracks"},
	"set":     {"playlist", "tracks"},
	"rename":  {"playlist", "name", "description"},
	"delete":  {"playlist", "playlists"},
	"restore": {"playlist", "public"},
}

func (o Op) present() []string {
	var f []string
	if o.Playlist != "" {
		f = append(f, "playlist")
	}
	if o.Playlists != nil {
		f = append(f, "playlists")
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
	if o.AllCopies {
		f = append(f, "all_copies")
	}
	return f
}

// refs is the playlists the op names: Playlists, or Playlist alone.
func (o Op) refs() []string {
	if o.Playlists != nil {
		return o.Playlists
	}
	return []string{o.Playlist}
}

// Problem is one thing wrong with a plan; Op is 1-based, 0 for the whole
// plan.
type Problem struct {
	Op   int
	Kind string
	// Code is the contract problem code; "" reads as invalid_value.
	Code    string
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
type InvalidPlanError struct {
	Problems []Problem
	// Path is the plan file's absolute path, set by the caller that read it.
	Path string
}

func (e *InvalidPlanError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "the plan has %d problem(s)", len(e.Problems))
	for _, p := range e.Problems {
		b.WriteString("\n  " + p.Where() + ": " + p.Message)
	}
	return b.String()
}

// StateError means a plan cannot run as checked (never checked, already
// applied, a playlist changed since), or undo has nothing to restore. Fix is
// the command that resolves it; Err is the underlying error, if any.
type StateError struct {
	// Code is the contract error code (docs/contract/errors.md).
	Code string
	Msg  string
	Fix  string
	Note string
	Err  error
}

func (e *StateError) Error() string { return e.Msg }

func (e *StateError) Unwrap() error { return e.Err }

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
		var se *json.SyntaxError
		var te *json.UnmarshalTypeError
		switch {
		case errors.As(err, &se):
			err = fmt.Errorf("%w (%s)", err, lineCol(data, se.Offset))
		case errors.As(err, &te):
			err = fmt.Errorf("%w (%s)", err, lineCol(data, te.Offset))
		}
		return nil, &InvalidPlanError{Problems: []Problem{{Code: "json_syntax", Message: "not a plan file: " + err.Error() +
			`; expected {"description": "...", "ops": [{"op": "add", "playlist": "...", "tracks": ["spotify:track:..."]}]}`, Fix: "spindle plan check --help"}}}
	}
	var probs []Problem
	if len(p.Ops) == 0 {
		probs = append(probs, Problem{Message: "no ops", Fix: "spindle plan check --help"})
	}
	for i, o := range p.Ops {
		allowed, ok := fields[o.Op]
		if !ok {
			probs = append(probs, Problem{Op: i + 1, Code: "invalid_value", Message: fmt.Sprintf("unknown op %q (ops: %s)", o.Op, strings.Join(OpNames, ", "))})
			continue
		}
		for _, f := range o.present() {
			if !slices.Contains(allowed, f) {
				probs = append(probs, Problem{Op: i + 1, Kind: o.Op, Code: "unknown_field", Message: fmt.Sprintf("%s does not take %q (it takes %s)", o.Op, f, strings.Join(allowed, ", "))})
			}
		}
		switch {
		case o.Playlist != "" && o.Playlists != nil:
			probs = append(probs, Problem{Op: i + 1, Kind: o.Op, Message: "give playlist (one) or playlists (a list), not both"})
		case o.Playlists != nil && len(o.Playlists) == 0:
			probs = append(probs, Problem{Op: i + 1, Kind: o.Op, Message: "playlists is empty; list the playlists to " + o.Op})
		}
	}
	if len(probs) > 0 {
		return nil, &InvalidPlanError{Problems: probs}
	}
	return &p, nil
}

func lineCol(data []byte, offset int64) string {
	before := data[:min(max(int(offset), 0), len(data))]
	line := bytes.Count(before, []byte("\n")) + 1
	col := len(before) - bytes.LastIndexByte(before, '\n')
	return fmt.Sprintf("line %d, column %d", line, col)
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

// Before is a playlist as the plan found it. Items is its entries in order
// (unavailable ones aside): what a resumed apply replays from and what undo
// restores. It is nil only in plans recorded before spindle kept it.
// Removed means it was not in the user's library (deleted); Public is its
// visibility, nil when unknown.
type Before struct {
	Snapshot    string   `json:"snapshot"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Items       []string `json:"items,omitzero"`
	Public      *bool    `json:"public,omitempty"`
	Removed     bool     `json:"removed,omitempty"`
}

// Request is one Spotify write. Playlist is a playlist ID, or "new:N" for
// the playlist op N creates. A delete removes the playlist from the library
// and leaves its visibility alone; a restore adds it back (and makes it
// public when Public). Both are safe to send twice.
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

func isLibrary(r Request) bool { return r.Kind == "delete" || r.Kind == "restore" }

// LibraryRun is how many requests from i on apply sends together: a run of
// consecutive deletes (or restores), at most spotify.MaxLibraryURIs; 1 for
// any other request.
func LibraryRun(reqs []Request, i int) int {
	if i >= len(reqs) || !isLibrary(reqs[i]) {
		return 1
	}
	n := 1
	for i+n < len(reqs) && reqs[i+n].Kind == reqs[i].Kind && n < spotify.MaxLibraryURIs {
		n++
	}
	return n
}

// Calls is how many Spotify requests apply sends for reqs: one per request,
// except that each run of consecutive deletes (or restores) goes as one
// request per spotify.MaxLibraryURIs playlists.
func Calls(reqs []Request) int {
	n := 0
	for i := 0; i < len(reqs); i += LibraryRun(reqs, i) {
		n++
	}
	return n
}

// State is what a check hands to apply, kept in plan_log.
type State struct {
	Before   map[string]Before   `json:"before"`
	Requests []Request           `json:"requests"`
	Expected map[string][]string `json:"expected"`
	Names    map[string]string   `json:"names"`
	Created  map[string]string   `json:"created"`
	Current  map[string]string   `json:"current"`
	// Pending is the create (its "new:N" key) sent without a recorded
	// answer; a resumed apply looks for the playlist before sending again.
	Pending string `json:"pending,omitempty"`
	// Unsure means the request a stopped apply failed on may have been
	// made (a network error, 5xx or interrupt, not a refusal).
	Unsure bool `json:"unsure,omitempty"`
	// Missing counts each playlist's unavailable entries at check time.
	Missing map[string]int `json:"missing,omitempty"`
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
	// Requests counts the requests that change its tracks or details. A
	// delete or restore is sent together with others and counted only in
	// Checked.Requests.
	Requests int `json:"requests"`
	// Deleted: the plan leaves it out of the library; Restored: the plan
	// brings it back from being deleted.
	Deleted  bool `json:"deleted,omitempty"`
	Restored bool `json:"restored,omitempty"`
}

// Checked is a plan that passed its check.
type Checked struct {
	File        string           `json:"file"`
	Hash        string           `json:"plan_hash"`
	CheckID     int64            `json:"check_id"`
	Description string           `json:"description,omitempty"`
	Playlists   []PlaylistChange `json:"playlists"`
	// Requests is how many Spotify requests apply will send (see Calls).
	Requests int      `json:"requests"`
	Warnings []string `json:"warnings"`
}

// MaxLookups caps Spotify track lookups for one check (tracks a plan adds
// that are not stored locally).
const MaxLookups = 100

// manyRequests is the request count above which check warns.
const manyRequests = 50

type item struct {
	uri  string
	orig int
}

type trackInfo struct {
	name, artists string
	// missing means Spotify has no such track.
	missing bool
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
	// reqs counts its own requests; deletes and restores are not, as they
	// go to Spotify together with other playlists'.
	reqs int
	// missing counts entries without an item, which shift positions.
	missing int
	// named maps names the plan used for it to an op that used them.
	named map[string]int
	// removed: not in the library at the current op; wasRemoved: before
	// the plan.
	removed, wasRemoved bool
}

func (t *target) uris() []string {
	out := make([]string, len(t.items))
	for i, it := range t.items {
		out[i] = it.uri
	}
	return out
}

// showFix is the command listing the playlist's entries, when it exists.
func (t *target) showFix() string {
	if t.isNew {
		return ""
	}
	return "spindle show playlist " + t.id + " --limit 0 --json"
}

type checker struct {
	db   *store.DB
	api  *spotify.Client
	plan *Plan
	// keys are each op's playlists: one, or several for a delete.
	keys    [][]string
	targets map[string]*target
	order   []string
	info    map[string]trackInfo
	probs   []Problem
	warns   []string
	reqs    []Request
	lookups int
	// skip marks ops refused before simulation (a rename to a taken name).
	skip map[int]bool
	file string
	opts CheckOptions
}

// CheckOptions adjusts Check. Force looks up tracks not stored locally
// even while Spotify's catalog quota is backed off.
type CheckOptions struct {
	Force bool
}

// ErrBackedOff means a check needed Spotify requests that a recorded
// back-off holds back.
var ErrBackedOff = errors.New("spotify asked spindle to back off")

func (c *checker) problem(i int, msg, fix string) {
	c.coded(i, "", msg, fix)
}

// coded records a problem with its contract code.
func (c *checker) coded(i int, code, msg, fix string) {
	c.probs = append(c.probs, Problem{Op: i + 1, Kind: c.plan.Ops[i].Op, Code: code, Message: msg, Fix: fix})
}

// Check validates a plan against the current state of its playlists (each
// refreshed from Spotify), simulates it, and records the check in plan_log.
// Problems come back together in an *InvalidPlanError.
func Check(ctx context.Context, db *store.DB, api *spotify.Client, file string, p *Plan, opts CheckOptions) (*Checked, error) {
	c := &checker{db: db, api: api, plan: p, targets: map[string]*target{}, info: map[string]trackInfo{}, skip: map[int]bool{}, file: file, opts: opts}
	// Ops on playlists that did not resolve are skipped, so the rest are
	// still checked and every problem is reported at once.
	if err := c.resolve(ctx); err != nil {
		return nil, err
	}
	old, latest, err := replaced(ctx, db)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, key := range c.order {
		if t := c.targets[key]; !t.isNew {
			ids = append(ids, t.id)
		}
	}
	// One pass reads every playlist's metadata in as few requests as it
	// can; only one Spotify still serves as it was before an apply is
	// polled on its own.
	metas, err := syncer.RefreshPlaylists(ctx, db, api, ids)
	if err != nil {
		return nil, err
	}
	for _, key := range c.order {
		t := c.targets[key]
		if t.isNew {
			continue
		}
		stale := func(s string) bool { return old[t.id][s] }
		meta, caughtUp, err := awaitRead(ctx, db, api, t.id, stale, metas[t.id])
		if err != nil {
			return nil, err
		}
		if !caughtUp {
			return nil, &StateError{Code: "stale_read", Msg: fmt.Sprintf("Spotify still shows %s as it was before plan apply %d after waiting %s (its reads can lag its writes)", meta.Name, latest[t.id], readBackWait()),
				Fix: "spindle plan check " + store.ShellQuote(file), Note: "wait a minute and check again", Err: ErrStaleRead}
		}
		if t.start, err = store.PlaylistItems(ctx, db, t.id); err != nil {
			return nil, err
		}
		if t.missing, err = store.MissingItems(ctx, db, t.id); err != nil {
			return nil, err
		}
		items := make([]string, len(t.start))
		for i, it := range t.start {
			items[i] = it.URI
		}
		t.name, t.public = meta.Name, meta.Public
		t.before = Before{Snapshot: meta.SnapshotID, Name: meta.Name, Description: meta.Description, Items: items, Public: meta.Public, Removed: t.wasRemoved}
		for ref, i := range t.named {
			if store.Fold(ref) != store.Fold(meta.Name) {
				c.problem(i, fmt.Sprintf("%q is now named %q in Spotify (renamed since the last sync); refer to it by ID (%s) or its current name", ref, meta.Name, t.id), "spindle sync --only playlists")
			}
		}
		for i, it := range t.start {
			t.items = append(t.items, item{it.URI, i})
			c.info[it.URI] = trackInfo{name: it.Name, artists: it.Artists}
		}
	}
	if err := c.lookupTracks(ctx); err != nil {
		return nil, err
	}
	for i, o := range p.Ops {
		c.simulate(i, o)
	}
	if len(c.probs) > 0 {
		slices.SortStableFunc(c.probs, func(a, b Problem) int { return a.Op - b.Op })
		return nil, &InvalidPlanError{Problems: c.probs}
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
				c.coded(i, "missing_field", "create needs a name", "")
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
			c.keys = append(c.keys, []string{key})
			c.addTarget(&target{key: key, isNew: true, name: o.Name, public: o.Public, description: o.Description})
			continue
		}
		var keys []string
		for _, ref := range o.refs() {
			key, err := c.resolveRef(ctx, i, ref, planNames)
			if err != nil {
				return err
			}
			if key != "" && slices.Contains(keys, key) {
				c.coded(i, "duplicate_playlist", fmt.Sprintf("%q is the same playlist as one listed before it (%s); list each once", ref, key), "")
				continue
			}
			keys = append(keys, key)
		}
		c.keys = append(c.keys, keys)
		key := keys[0]
		if o.Op == "rename" && strings.TrimSpace(o.Name) != "" && key != "" {
			if err := c.checkRename(ctx, i, key, o.Name, planNames); err != nil {
				return err
			}
			planNames[store.Fold(o.Name)] = key
		}
	}
	return nil
}

// checkRename refuses a name another playlist already has (in Spotify or
// earlier in the plan), as create does.
func (c *checker) checkRename(ctx context.Context, i int, key, name string, planNames map[string]string) error {
	if other := planNames[store.Fold(name)]; other != "" && other != key {
		c.problem(i, fmt.Sprintf("another op already names a playlist %q", name), "")
		c.skip[i] = true
		return nil
	}
	existing, err := store.PlaylistsNamed(ctx, c.db, name)
	if err != nil {
		return err
	}
	for _, e := range existing {
		if e.ID != key {
			c.problem(i, fmt.Sprintf("you already have a playlist named %q (%s); pick another name", name, e.ID), "spindle playlist ls")
			c.skip[i] = true
			break
		}
	}
	return nil
}

func (c *checker) addTarget(t *target) {
	if _, ok := c.targets[t.key]; !ok {
		c.targets[t.key] = t
		c.order = append(c.order, t.key)
	}
}

func playlistIDs(ps []store.PlaylistInfo) string {
	ids := make([]string, len(ps))
	for i, p := range ps {
		ids[i] = p.ID
	}
	return strings.Join(ids, ", ")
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
	byName := false
	if id, ok := store.ParseRef("playlist", ref); ok {
		info, err := store.GetPlaylistInfo(ctx, c.db, id)
		var nf *store.NotFoundError
		if errors.As(err, &nf) {
			c.coded(i, "not_found", fmt.Sprintf("%s is not one of your stored playlists (only your own playlists are synced)", ref), "spindle playlist ls")
			return "", nil
		}
		if err != nil {
			return "", err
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
		byName = true
		switch {
		case len(managed) == 1:
			p = managed[0]
		case len(managed) > 1:
			c.coded(i, "ambiguous", fmt.Sprintf("%d managed playlists are named %q (%s); give the ID", len(managed), ref, playlistIDs(managed)), "")
			return "", nil
		case len(named) > 1:
			c.coded(i, "ambiguous", fmt.Sprintf("%d playlists are named %q (%s) and none is managed; give the ID of the one to change, once the user has opted it in", len(named), ref, playlistIDs(named)), "spindle playlist ls")
			return "", nil
		case len(named) == 1:
			p = named[0]
		default:
			c.coded(i, "not_found", fmt.Sprintf("no playlist of yours is named %q", ref), "spindle playlist ls")
			return "", nil
		}
	}
	if !p.Managed {
		c.coded(i, "not_managed", fmt.Sprintf("%s (%s) is not managed, so spindle may not change it; opting it in is the user's decision, so ask them before running the fix", p.Name, p.ID), "spindle playlist manage "+p.ID)
		return "", nil
	}
	// A deleted playlist resolves by ID, so a restore op can name it;
	// simulate refuses other ops on it.
	removed := p.RemovedAt != ""
	c.addTarget(&target{key: p.ID, id: p.ID, name: p.Name, named: map[string]int{}, removed: removed, wasRemoved: removed})
	if _, seen := c.targets[p.ID].named[ref]; byName && !seen {
		c.targets[p.ID].named[ref] = i
	}
	return p.ID, nil
}

func base62(s string) bool {
	for _, r := range s {
		if !('0' <= r && r <= '9' || 'a' <= r && r <= 'z' || 'A' <= r && r <= 'Z') {
			return false
		}
	}
	return true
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
		if id, ok := store.ParseRef(kind, s); ok && len(id) == 22 && base62(id) {
			return "spotify:" + kind + ":" + id, true
		}
	}
	return "", false
}

func isLocal(u string) bool { return strings.HasPrefix(u, "spotify:local:") }

func (c *checker) uris(i int, refs []string) ([]string, bool) {
	ok := true
	out := make([]string, 0, len(refs))
	for _, r := range refs {
		u, valid := TrackURI(r)
		if !valid {
			c.coded(i, "invalid_uri", fmt.Sprintf("%q is not a track URI (spotify:track:<22-character base62 ID>) or open.spotify.com track URL", r), "spindle resolve \"<artist> - <title>\"")
			ok = false
			continue
		}
		out = append(out, u)
	}
	return out, ok
}

// lookupTracks finds names for tracks the plan may add, from the local
// database or, for tracks not stored, from Spotify (at most MaxLookups).
func (c *checker) lookupTracks(ctx context.Context) error {
	var remote []string
	queued := map[string]bool{}
	for _, o := range c.plan.Ops {
		if o.Op != "add" && o.Op != "create" && o.Op != "set" {
			continue
		}
		for _, r := range o.Tracks {
			u, ok := TrackURI(r)
			if _, known := c.info[u]; !ok || known || queued[u] {
				continue
			}
			kind, id, _ := spotify.ParseURI(u)
			if kind != "track" {
				c.info[u] = trackInfo{name: u}
				continue
			}
			name, artists, found, err := store.TrackBrief(ctx, c.db, id)
			if err != nil {
				return err
			}
			if found {
				c.info[u] = trackInfo{name: name, artists: artists}
			} else {
				queued[u] = true
				remote = append(remote, id)
			}
		}
	}
	if len(remote) > MaxLookups {
		c.probs = append(c.probs, Problem{Message: fmt.Sprintf("%d tracks are not stored locally and would each need a Spotify lookup; split the plan so one check looks up at most %d", len(remote), MaxLookups)})
		return nil
	}
	if len(remote) > 0 && !c.opts.Force {
		b, ok, err := syncer.BackedOff(ctx, c.db, spotify.BucketCatalog)
		if err != nil {
			return err
		}
		if ok {
			return &StateError{Code: "backed_off", Msg: fmt.Sprintf("%d tracks are not stored locally and need a Spotify lookup, which waits until %s (%s)", len(remote), b.Until.Local().Format("2006-01-02 15:04"), b.Reason),
				Fix: "spindle plan check --force " + store.ShellQuote(c.file), Note: "--force looks them up anyway and may spend more quota", Err: ErrBackedOff}
		}
	}
	for _, id := range remote {
		t, err := c.api.Track(ctx, id)
		c.lookups++
		var ae *spotify.APIError
		if errors.As(err, &ae) && (ae.Status == 404 || ae.Status == 400) {
			c.info[spotify.TrackURI(id)] = trackInfo{missing: true}
			continue
		}
		if err != nil {
			return err
		}
		names := make([]string, len(t.Artists))
		for j, a := range t.Artists {
			names[j] = a.Name
		}
		c.info[spotify.TrackURI(id)] = trackInfo{name: t.Name, artists: strings.Join(names, ", ")}
	}
	return nil
}

func (c *checker) label(u string) string {
	in := c.info[u]
	switch {
	case in.name == "":
		return u
	case in.artists == "":
		return in.name
	}
	return in.artists + " - " + in.name
}

func (c *checker) entry(pos int, u string) Entry {
	in := c.info[u]
	return Entry{Position: pos, URI: u, Name: in.name, Artists: in.artists}
}

func (c *checker) request(t *target, r Request) {
	r.Playlist = t.key
	c.reqs = append(c.reqs, r)
	if !isLibrary(r) {
		t.reqs++
	}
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

func joinInts(xs []int) string {
	s := make([]string, len(xs))
	for i, x := range xs {
		s[i] = strconv.Itoa(x)
	}
	return strings.Join(s, ", ")
}

func (c *checker) simulate(i int, o Op) {
	if c.skip[i] {
		return
	}
	for _, key := range c.keys[i] {
		if t := c.targets[key]; t != nil {
			c.simulateOn(i, o, t)
		}
	}
}

// simulateOn applies op i to one of its playlists.
func (c *checker) simulateOn(i int, o Op, t *target) {
	if t.removed && o.Op != "restore" {
		c.coded(i, "playlist_deleted", fmt.Sprintf("%s (%s) is not in your library at this op (it was deleted); a restore op before this one brings it back", t.name, t.id), "")
		return
	}
	switch o.Op {
	case "create":
		desc := ""
		if o.Description != nil {
			desc = *o.Description
		}
		name := o.Name
		c.request(t, Request{Kind: "create", Name: &name, Description: &desc, Public: o.Public != nil && *o.Public})
		if len(o.Tracks) > 0 {
			c.addTracks(i, t, o.Tracks, nil, false)
		}
	case "add":
		if len(o.Tracks) == 0 {
			c.coded(i, "missing_field", "add needs tracks", "")
			return
		}
		c.addTracks(i, t, o.Tracks, o.Position, o.AllowDuplicates)
	case "remove":
		if len(o.Tracks) == 0 {
			c.coded(i, "missing_field", "remove needs tracks", "")
			return
		}
		c.removeTracks(i, t, o.Tracks, o.AllCopies)
	case "reorder":
		if uris, ok := c.uris(i, o.Tracks); ok {
			c.reorderTo(i, t, uris)
		}
	case "set":
		if o.Tracks == nil {
			c.coded(i, "missing_field", "set needs tracks: every entry the playlist should have, in order ([] empties it)", "")
			return
		}
		c.set(i, t, o.Tracks)
	case "rename":
		c.rename(i, t, o)
	case "delete":
		if t.isNew {
			c.coded(i, "op_on_created_playlist", "a plan cannot delete a playlist it creates; leave out the create", "")
			return
		}
		c.request(t, Request{Kind: "delete"})
		t.removed = true
	case "restore":
		if !t.removed {
			c.coded(i, "not_deleted", fmt.Sprintf("%s (%s) is in your library at this op; restore brings back a deleted playlist", t.name, t.id), "")
			return
		}
		// Visibility stays as it was unless public asks to make it public.
		public := o.Public != nil && *o.Public
		c.request(t, Request{Kind: "restore", Public: public})
		t.removed = false
		if public {
			t.public = &public
		}
	}
}

// addable reports, as problems, tracks that cannot be added.
func (c *checker) addable(i int, uris []string) bool {
	ok := true
	for _, u := range uris {
		switch {
		case isLocal(u):
			c.coded(i, "local_track_not_allowed", fmt.Sprintf("%s is a local file; the Web API cannot add local files", u), "")
			ok = false
		case c.info[u].missing:
			c.coded(i, "not_found", fmt.Sprintf("Spotify has no track %s", u), "spindle resolve \"<artist> - <title>\"")
			ok = false
		}
	}
	return ok
}

func (c *checker) addTracks(i int, t *target, refs []string, position *int, allowDup bool) {
	uris, ok := c.uris(i, refs)
	ok = c.addable(i, uris) && ok
	if !allowDup {
		first := map[string]int{}
		for j, it := range t.items {
			if _, seen := first[it.uri]; !seen {
				first[it.uri] = j
			}
		}
		listed := map[string]bool{}
		for _, u := range uris {
			if listed[u] {
				c.coded(i, "duplicate_track", fmt.Sprintf("%s is listed twice", c.label(u)), "")
				ok = false
			} else if at, has := first[u]; has {
				c.coded(i, "duplicate_track", fmt.Sprintf("%s is already in %s (position %d); set \"allow_duplicates\": true to add another copy", c.label(u), t.name, at), "")
				ok = false
			}
			listed[u] = true
		}
	}
	pos := len(t.items)
	if position != nil {
		switch {
		case t.missing > 0:
			c.coded(i, "position_with_unavailable", fmt.Sprintf("%s has %d unavailable entries that shift positions; add without position (appends), or remove them in Spotify first", t.name, t.missing), "")
			return
		case *position < 0 || *position > len(t.items):
			c.coded(i, "position_out_of_range", fmt.Sprintf("position %d is outside 0..%d (the playlist's length at this op)", *position, len(t.items)), "")
			return
		}
		pos = *position
	}
	if n := len(t.items) + t.missing + len(uris); n > MaxPlaylistItems {
		c.problem(i, fmt.Sprintf("%s would have %d entries; Spotify allows %d", t.name, n, MaxPlaylistItems), "")
		return
	}
	if ok {
		c.insert(t, uris, position != nil, pos)
	}
}

// MaxPlaylistItems is Spotify's limit on a playlist's length.
const MaxPlaylistItems = 10000

func (c *checker) insert(t *target, uris []string, positioned bool, pos int) {
	for start := 0; start < len(uris); start += spotify.MaxItemsPerWrite {
		r := Request{Kind: "add", URIs: uris[start:min(start+spotify.MaxItemsPerWrite, len(uris))]}
		if positioned {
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
}

func (c *checker) removeTracks(i int, t *target, refs []string, allCopies bool) {
	uris, ok := c.uris(i, refs)
	seen := map[string]bool{}
	var drop []string
	for _, u := range uris {
		if seen[u] {
			continue
		}
		seen[u] = true
		pos := positions(t.items, u)
		switch {
		case len(pos) == 0:
			c.coded(i, "track_not_in_playlist", fmt.Sprintf("%s is not in %s at this op", c.label(u), t.name), t.showFix())
			ok = false
		case len(pos) > 1 && !allCopies:
			c.coded(i, "copies_need_all_copies", fmt.Sprintf("%s is in %s %d times (positions %s) and remove takes out every copy; set \"all_copies\": true, or keep one copy with a set op listing it once",
				c.label(u), t.name, len(pos), joinInts(pos)), "spindle plan check --help")
			ok = false
		}
		drop = append(drop, u)
	}
	if ok {
		c.remove(t, drop)
	}
}

func (c *checker) remove(t *target, drop []string) {
	for start := 0; start < len(drop); start += spotify.MaxItemsPerWrite {
		c.request(t, Request{Kind: "remove", URIs: drop[start:min(start+spotify.MaxItemsPerWrite, len(drop))]})
	}
	gone := map[string]bool{}
	for _, u := range drop {
		gone[u] = true
	}
	t.items = slices.DeleteFunc(t.items, func(it item) bool { return gone[it.uri] })
}

// reorderTo moves the playlist's entries into the order of want, which
// must list each entry exactly once.
func (c *checker) reorderTo(i int, t *target, want []string) {
	if t.missing > 0 {
		c.problem(i, fmt.Sprintf("%s has %d unavailable entries that shift positions, so it cannot be reordered safely; remove them in Spotify first", t.name, t.missing), "")
		return
	}
	cur := t.uris()
	ids, missing, extra := Identities(cur, want)
	if len(missing) > 0 || len(extra) > 0 {
		msg := fmt.Sprintf("reorder must list every entry of %s exactly once, as the playlist stands at this op (%d entries, %d listed)", t.name, len(cur), len(want))
		if len(missing) > 0 {
			msg += "; missing: " + c.labels(missing)
		}
		if len(extra) > 0 {
			msg += "; not in the playlist (or listed too often): " + c.labels(extra)
		}
		c.problem(i, msg, t.showFix())
		return
	}
	identity := make([]int, len(cur))
	for j := range identity {
		identity[j] = j
	}
	moves := Moves(identity, ids)
	if len(moves) == 0 && c.plan.Ops[i].Op == "reorder" {
		c.warns = append(c.warns, fmt.Sprintf("op %d: %s is already in that order", i+1, t.name))
	}
	for _, m := range moves {
		c.request(t, Request{Kind: "move", Move: &m})
		t.items = ApplyMove(t.items, m)
	}
	t.moves += len(moves)
}

// set makes the playlist exactly the given entries: it removes tracks the
// playlist has too many copies of (every copy), appends what is missing,
// and moves everything into order.
func (c *checker) set(i int, t *target, refs []string) {
	want, ok := c.uris(i, refs)
	if !ok {
		return
	}
	drop, add := SetDiff(t.uris(), want)
	if !c.addable(i, add) {
		return
	}
	if len(want)+t.missing > MaxPlaylistItems {
		c.problem(i, fmt.Sprintf("set leaves %d entries; Spotify allows %d", len(want)+t.missing, MaxPlaylistItems), "")
		return
	}
	if len(drop) > 0 {
		c.remove(t, drop)
	}
	if len(add) > 0 {
		c.insert(t, add, false, len(t.items))
	}
	if !slices.Equal(t.uris(), want) {
		c.reorderTo(i, t, want)
	}
}

func (c *checker) rename(i int, t *target, o Op) {
	if t.isNew {
		c.problem(i, "set the name and description in the create op instead", "")
		return
	}
	if strings.TrimSpace(o.Name) == "" && o.Description == nil {
		c.coded(i, "missing_field", "rename needs a name, a description, or both", "")
		return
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

// SetDiff returns what turns cur into a list with want's entries: tracks to
// remove (every copy; those cur has more of than want) and tracks to
// append, in want's order. Reordering may still be needed.
func SetDiff(cur, want []string) (drop, add []string) {
	curN, wantN := counts(cur), counts(want)
	dropped := map[string]bool{}
	for _, u := range cur {
		if curN[u] > wantN[u] && !dropped[u] {
			dropped[u] = true
			drop = append(drop, u)
		}
	}
	have := map[string]int{}
	for _, u := range cur {
		if !dropped[u] {
			have[u]++
		}
	}
	for _, u := range want {
		if have[u] > 0 {
			have[u]--
			continue
		}
		add = append(add, u)
	}
	return drop, add
}

func counts(xs []string) map[string]int {
	m := map[string]int{}
	for _, x := range xs {
		m[x]++
	}
	return m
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
		Created: map[string]string{}, Current: map[string]string{}, Missing: map[string]int{}}
	out := &Checked{File: file, Hash: c.plan.Hash(), Description: c.plan.Description, Requests: Calls(c.reqs), Warnings: c.warns, Playlists: []PlaylistChange{}}
	if out.Warnings == nil {
		out.Warnings = []string{}
	}
	moves := 0
	for _, key := range c.order {
		t := c.targets[key]
		moves += t.moves
		pc := PlaylistChange{ID: t.id, Name: t.name, New: t.isNew, RenamedFrom: t.renamedFrom, Description: t.description,
			Before: len(t.start), After: len(t.items), Added: []Entry{}, Removed: []Entry{}, Moves: t.moves, Requests: t.reqs}
		pc.Deleted = t.removed && !t.wasRemoved
		pc.Restored = t.wasRemoved && !t.removed
		if t.isNew || pc.Restored {
			pc.Public = t.public
			if pc.Public == nil && t.isNew {
				f := false
				pc.Public = &f
			}
		}
		if !t.isNew {
			st.Before[t.id] = t.before
			st.Missing[t.id] = t.missing
		}
		kept := map[int]bool{}
		for j, it := range t.items {
			if it.orig < 0 {
				pc.Added = append(pc.Added, c.entry(j, it.uri))
			} else {
				kept[it.orig] = true
			}
		}
		for j, it := range t.start {
			if !kept[j] {
				c.info[it.URI] = trackInfo{name: it.Name, artists: it.Artists}
				pc.Removed = append(pc.Removed, c.entry(j, it.URI))
			}
		}
		st.Expected[key], st.Names[key] = t.uris(), t.name
		out.Playlists = append(out.Playlists, pc)
	}
	switch {
	case len(c.reqs) == 0:
		out.Warnings = append(out.Warnings, "the plan changes nothing")
	case out.Requests > manyRequests:
		out.Warnings = append(out.Warnings, fmt.Sprintf("the plan makes %d Spotify requests (%d of them moves), from the quota every spindle command shares", out.Requests, moves))
	}
	state, err := json.Marshal(st)
	if err != nil {
		return nil, err
	}
	if err := store.PruneChecks(ctx, c.db); err != nil {
		return nil, err
	}
	out.CheckID, err = store.InsertPlanLog(ctx, c.db, &store.PlanLog{Action: "check", Hash: out.Hash, Plan: c.plan.Canonical(), File: file,
		Status: "ok", State: string(state), Total: len(c.reqs)})
	return out, err
}
