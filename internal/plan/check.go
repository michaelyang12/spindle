package plan

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/michaelyang12/spindle/internal/contract"
	"github.com/michaelyang12/spindle/internal/match"
	"github.com/michaelyang12/spindle/internal/planfile"
	"github.com/michaelyang12/spindle/internal/spotify"
	"github.com/michaelyang12/spindle/internal/store"
	"github.com/michaelyang12/spindle/internal/syncer"
)

// MaxLookups caps Spotify track lookups for one check (tracks a plan adds
// that are not stored locally).
const MaxLookups = 100

// manyRequests is the request count above which check warns.
const manyRequests = 50

// item is one entry of a playlist as the simulation leaves it: orig is its
// position before the plan (-1 for an entry the plan adds), src the plan
// element that added it.
type item struct {
	uri  string
	orig int
	src  source
}

type trackInfo struct {
	name, artists string
	// ref is the track, when it is one spindle knows.
	ref *contract.TrackRef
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
	// nameBy, descriptionBy and publicBy are the ops that last set them.
	nameBy, descriptionBy, publicBy *source
	// removedBy is the plan element that removed each entry the playlist
	// held, by its position before the plan.
	removedBy map[int]source
	moves     int
	// reqs counts its own requests; deletes and restores are not, as they
	// go to Spotify together with other playlists'.
	reqs int
	// missing counts entries without an item, which shift positions.
	missing int
	// named maps names the plan used for it to the pointer of a
	// reference that used them.
	named map[string]string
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
	warns   []Problem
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
	// Source is where the plan was read from; DocumentHash the SHA-256
	// of its bytes.
	Source       contract.PlanSource
	DocumentHash string
}

// ErrBackedOff means a check needed Spotify requests that a recorded
// back-off holds back.
var ErrBackedOff = errors.New("spotify asked spindle to back off")

// at records a problem at the plan element ptr points to, found in phase
// (resolve or simulate). The returned problem may be amended.
func (c *checker) at(ptr, code, phase, msg, fix string) *Problem {
	p := c.plan.NewProblem(code, phase, ptr, msg)
	p.Fix = fix
	c.probs = append(c.probs, p)
	return &c.probs[len(c.probs)-1]
}

// warn records a warning at ptr.
func (c *checker) warn(ptr, code, msg string) {
	w := c.plan.NewProblem(code, "simulate", ptr, msg)
	w.Severity = "warning"
	c.warns = append(c.warns, w)
}

func opPtr(i int) string { return "/ops/" + strconv.Itoa(i) }

// Check validates a plan against the current state of its playlists (each
// refreshed from Spotify), simulates it, and records the check in plan_log.
// Problems come back together in an *InvalidPlanError.
func Check(ctx context.Context, db *store.DB, api *spotify.Client, file string, p *Plan, opts CheckOptions) (*CheckResult, error) {
	before := sent(api)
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
		for ref, ptr := range t.named {
			if match.Key(ref) != match.Key(meta.Name) {
				p := c.at(ptr, "conflict", "resolve", fmt.Sprintf("%q is now named %q in Spotify (renamed since the last sync); refer to it by ID (%s) or its current name", ref, meta.Name, t.id), "spindle sync --only playlists")
				p.Value = ref
			}
		}
		for i, it := range t.start {
			t.items = append(t.items, item{uri: it.URI, orig: i})
			if _, known := c.info[it.URI]; known {
				continue
			}
			in := trackInfo{name: it.Name, artists: it.Artists}
			if it.TrackID != "" && itemType(it.URI) == "track" {
				e, err := store.TrackEntity(ctx, db, it.TrackID)
				if err == nil {
					in.ref = &e.TrackRef
				} else if !errors.Is(err, sql.ErrNoRows) {
					return nil, err
				}
			}
			c.info[it.URI] = in
		}
	}
	if err := c.lookupTracks(ctx); err != nil {
		return nil, err
	}
	for i, o := range p.Ops {
		c.simulate(i, o)
	}
	if len(c.probs) > 0 {
		planfile.Sort(c.probs)
		return nil, &InvalidPlanError{Problems: c.probs, PhasesRun: []string{"syntax", "schema", "resolve", "simulate"}}
	}
	out, err := c.record(ctx)
	if err != nil {
		return nil, err
	}
	out.Requests = sent(api).Sub(before)
	return out, nil
}

// sent is the requests api has sent so far.
func sent(api *spotify.Client) contract.RequestCounts {
	if api == nil {
		return contract.RequestCounts{ByBucket: map[string]int64{}}
	}
	n, by := api.Sent()
	return contract.RequestCounts{Sent: n, ByBucket: by}
}

// resolve maps every op to its playlist, without touching Spotify.
func (c *checker) resolve(ctx context.Context) error {
	// planNames maps the match keys of names that create and rename ops
	// introduce to their playlists' keys (plan_ref matches).
	planNames := map[string]string{}
	for i, o := range c.plan.Ops {
		if o.Op == "create" {
			key := "new:" + strconv.Itoa(i+1)
			if err := c.checkName(ctx, i, key, o.Name, planNames); err != nil {
				return err
			}
			planNames[match.Key(o.Name)] = key
			c.keys = append(c.keys, []string{key})
			t := &target{key: key, isNew: true, name: o.Name, public: o.Public, description: o.Description, removedBy: map[int]source{}}
			src := &source{opPtr(i), o.Why}
			t.nameBy, t.publicBy = src, src
			if o.Description != nil {
				t.descriptionBy = src
			}
			c.addTarget(t)
			continue
		}
		var keys []string
		for k, ref := range o.Refs() {
			ptr := o.RefPointer(i, k)
			key, err := c.resolveRef(ctx, ptr, ref, planNames)
			if err != nil {
				return err
			}
			if key != "" && slices.Contains(keys, key) {
				c.at(ptr, "duplicate_playlist", "resolve", fmt.Sprintf("%q is the same playlist as one listed before it (%s); list each once", ref, key), "")
				key = ""
			}
			keys = append(keys, key)
		}
		c.keys = append(c.keys, keys)
		if o.Op == "rename" && o.Name != "" && keys[0] != "" {
			if err := c.checkName(ctx, i, keys[0], o.Name, planNames); err != nil {
				return err
			}
			planNames[match.Key(o.Name)] = keys[0]
		}
	}
	return nil
}

// checkName refuses a create or rename to a name another playlist already
// has, by match key: in the library or earlier in the plan.
func (c *checker) checkName(ctx context.Context, i int, key, name string, planNames map[string]string) error {
	ptr := opPtr(i) + "/name"
	if other := planNames[match.Key(name)]; other != "" && other != key {
		p := c.at(ptr, "create_name_taken", "resolve", fmt.Sprintf("another op already names a playlist %q", name), "")
		p.Value = name
		c.skip[i] = true
		return nil
	}
	existing, err := store.PlaylistsNamed(ctx, c.db, name)
	if err != nil {
		return err
	}
	for _, e := range existing {
		if e.ID != key {
			p := c.at(ptr, "create_name_taken", "resolve", fmt.Sprintf("you already have a playlist named %q (%s); pick another name, or add to it by ID", name, e.ID), "spindle playlist ls")
			p.Value, p.Details["playlist_id"] = name, e.ID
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

// resolveRef finds the playlist a reference names (docs/contract/
// matching.md): a name an earlier op introduced (plan_ref), else a library
// playlist by ID, URI, URL or name, with the managed tie-break. Only
// managed playlists may be changed. It returns "" after recording a
// problem.
func (c *checker) resolveRef(ctx context.Context, ptr, ref string, planNames map[string]string) (string, error) {
	if key := planNames[match.Key(ref)]; key != "" && !store.IsReference(ref) {
		return key, nil
	}
	id, m, err := store.Lookup(ctx, c.db, "playlist", ref, "managed")
	var (
		nf  *store.NotFoundError
		amb *store.AmbiguousError
		km  *store.KindMismatchError
	)
	switch {
	case errors.As(err, &km):
		p := c.at(ptr, "kind_mismatch", "resolve", err.Error(), "")
		p.Value, p.Details["expected"], p.Details["got"] = ref, km.Expected, km.Got
		return "", nil
	case errors.As(err, &nf):
		msg := fmt.Sprintf("no playlist of yours is named %q", ref)
		if nf.ByID {
			msg = fmt.Sprintf("%s is not one of your stored playlists (only your own playlists are synced)", ref)
		}
		p := c.at(ptr, "not_found", "resolve", msg, "spindle playlist ls")
		p.Value, p.Match = ref, m
		return "", nil
	case errors.As(err, &amb):
		ids := tiedIDs(m)
		p := c.at(ptr, "ambiguous", "resolve", fmt.Sprintf("%d playlists match %q (%s) and the managed tie-break does not settle it; give the ID",
			len(ids), ref, strings.Join(ids, ", ")), "")
		p.Value, p.Match = ref, m
		return "", nil
	case err != nil:
		return "", err
	}
	info, err := store.GetPlaylistInfo(ctx, c.db, id)
	if err != nil {
		return "", err
	}
	if !info.Managed {
		p := c.at(ptr, "not_managed", "resolve", fmt.Sprintf("%s (%s) is not managed, so spindle may not change it; opting it in is the user's decision, so ask them before running the fix", info.Name, info.ID), "spindle playlist manage "+info.ID)
		p.Value = ref
		return "", nil
	}
	// A deleted playlist resolves by ID, so a restore op can name it;
	// simulate refuses other ops on it.
	removed := info.RemovedAt != ""
	c.addTarget(&target{key: info.ID, id: info.ID, name: info.Name, named: map[string]string{}, removedBy: map[int]source{}, removed: removed, wasRemoved: removed})
	if byName := m.Top.MatchType != "id"; byName {
		if _, seen := c.targets[info.ID].named[ref]; !seen {
			c.targets[info.ID].named[ref] = ptr
		}
	}
	return info.ID, nil
}

func isLocal(u string) bool { return strings.HasPrefix(u, "spotify:local:") }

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
			u := r
			if _, known := c.info[u]; known || queued[u] {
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
				e, err := store.TrackEntity(ctx, c.db, id)
				if err != nil {
					return err
				}
				c.info[u] = trackInfo{name: name, artists: artists, ref: &e.TrackRef}
			} else {
				queued[u] = true
				remote = append(remote, id)
			}
		}
	}
	if len(remote) > MaxLookups {
		p := c.at("/ops", "invalid_value", "resolve", fmt.Sprintf("%d tracks are not stored locally and would each need a Spotify lookup; split the plan so one check looks up at most %d", len(remote), MaxLookups), "")
		p.Details["limit"], p.Details["lookups"] = MaxLookups, len(remote)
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
		ref := store.SpotifyTrackRef(*t)
		c.info[spotify.TrackURI(id)] = trackInfo{name: t.Name, artists: strings.Join(names, ", "), ref: &ref}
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

func (c *checker) request(t *target, r Request) {
	r.Playlist = t.key
	c.reqs = append(c.reqs, r)
	if !isLibrary(r) {
		t.reqs++
	}
}

// tiedIDs are the IDs of the candidates tied for the top of an ambiguous
// match: those with the first candidate's match type.
func tiedIDs(m *contract.MatchResult) []string {
	var ids []string
	for _, cand := range m.Candidates.Items {
		if cand.MatchType != m.Candidates.Items[0].MatchType {
			break
		}
		data, _ := json.Marshal(cand.Entity)
		var e struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(data, &e) == nil && e.ID != "" {
			ids = append(ids, e.ID)
		}
	}
	return ids
}
