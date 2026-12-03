package plan

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/michaelyang12/spindle/internal/contract"
	"github.com/michaelyang12/spindle/internal/planfile"
	"github.com/michaelyang12/spindle/internal/store"
)

// CheckTTL is how long a check stays valid for plan apply.
const CheckTTL = 30 * 24 * time.Hour

// CheckResult is a recorded check: the data of urn:spindle:plan.check:2.
type CheckResult struct {
	CheckID               int64                  `json:"check_id"`
	CheckedAt             string                 `json:"checked_at"`
	ExpiresAt             string                 `json:"expires_at"`
	Source                contract.PlanSource    `json:"source"`
	PlanHash              string                 `json:"plan_hash"`
	DocumentHash          string                 `json:"document_hash"`
	Description           *string                `json:"description"`
	Undoes                *planfile.Undoes       `json:"undoes"`
	NormalizedPlan        map[string]any         `json:"normalized_plan"`
	Playlists             []CheckPlaylist        `json:"playlists"`
	Progress              contract.Progress      `json:"progress"`
	SharedSpotifyRequests contract.DoneTotal     `json:"shared_spotify_requests"`
	Requests              contract.RequestCounts `json:"requests"`
	Warnings              []contract.Problem     `json:"warnings"`
}

// CheckPlaylist is what a plan does to one playlist.
type CheckPlaylist struct {
	Key              string            `json:"key"`
	ID               *string           `json:"id"`
	Name             string            `json:"name"`
	Created          bool              `json:"created"`
	Deleted          bool              `json:"deleted"`
	Restored         bool              `json:"restored"`
	BaseSnapshotID   *string           `json:"base_snapshot_id"`
	BeforeTrackCount *int              `json:"before_track_count"`
	AfterTrackCount  int               `json:"after_track_count"`
	Changes          Changes           `json:"changes"`
	Added            []DiffEntry       `json:"added"`
	Removed          []DiffEntry       `json:"removed"`
	Result           []DiffEntry       `json:"result"`
	MoveCount        int               `json:"move_count"`
	Progress         contract.Progress `json:"progress"`
}

// Changes are the playlist details a plan sets; nil when it does not.
type Changes struct {
	Name        *Change[string] `json:"name"`
	Description *Change[string] `json:"description"`
	Public      *Change[bool]   `json:"public"`
}

// Change is one detail's value before and after the plan, and the op that
// sets the final value.
type Change[T any] struct {
	From   *T      `json:"from"`
	To     T       `json:"to"`
	Source string  `json:"source"`
	Why    *string `json:"why"`
}

// DiffEntry is one playlist entry in a diff. Source is the plan element
// that added or removed it; nil in a result for an entry the playlist
// already held.
type DiffEntry struct {
	Position int                `json:"position"`
	URI      string             `json:"uri"`
	ItemType string             `json:"item_type"`
	Name     *string            `json:"name"`
	Track    *contract.TrackRef `json:"track"`
	Source   *string            `json:"source"`
	Why      *string            `json:"why"`
}

// PlaylistKey is a playlist's key in plan output: its ID, or for one the
// plan creates, the pointer of the creating op.
func PlaylistKey(key string) string {
	if n, ok := strings.CutPrefix(key, "new:"); ok {
		i, _ := strconv.Atoi(n)
		return opPtr(i - 1)
	}
	return key
}

func itemType(uri string) string {
	switch {
	case strings.HasPrefix(uri, "spotify:episode:"):
		return "episode"
	case isLocal(uri):
		return "local"
	}
	return "track"
}

func (c *checker) entry(pos int, uri string, src *source) DiffEntry {
	in := c.info[uri]
	e := DiffEntry{Position: pos, URI: uri, ItemType: itemType(uri)}
	if in.name != "" {
		name := in.name
		e.Name = &name
	}
	if e.ItemType == "track" {
		e.Track = in.ref
	}
	if src != nil {
		ptr := src.ptr
		e.Source, e.Why = &ptr, src.why
	}
	return e
}

// progress counts a playlist's steps and its own Spotify requests; deletes
// and restores go to Spotify together and count in the shared requests.
func progress(reqs []Request, key string) contract.Progress {
	var p contract.Progress
	for _, r := range reqs {
		if r.Playlist != key {
			continue
		}
		p.Steps.Total++
		if !isLibrary(r) {
			p.SpotifyRequests.Total++
		}
	}
	return p
}

// sharedRequests is the requests that serve several playlists at once.
func sharedRequests(reqs []Request) int {
	own := 0
	for _, r := range reqs {
		if !isLibrary(r) {
			own++
		}
	}
	return Calls(reqs) - own
}

// record builds the diff and stores the check.
func (c *checker) record(ctx context.Context) (*CheckResult, error) {
	st := State{Before: map[string]Before{}, Requests: c.reqs, Expected: map[string][]string{}, Names: map[string]string{},
		Created: map[string]string{}, Current: map[string]string{}, Missing: map[string]int{}}
	out := &CheckResult{Source: c.opts.Source, PlanHash: c.plan.Hash(), DocumentHash: c.opts.DocumentHash, Description: c.plan.Description,
		Undoes: c.plan.Undoes, NormalizedPlan: c.plan.Normalized(), Playlists: []CheckPlaylist{},
		Progress:              contract.Progress{Steps: contract.DoneTotal{Total: len(c.reqs)}, SpotifyRequests: contract.DoneTotal{Total: Calls(c.reqs)}},
		SharedSpotifyRequests: contract.DoneTotal{Total: sharedRequests(c.reqs)}}
	moves := 0
	for _, key := range c.order {
		t := c.targets[key]
		moves += t.moves
		pc := c.playlist(t)
		st.Playlists = append(st.Playlists, StatePlaylist{Key: key, Name: t.name, Created: pc.Created, Deleted: pc.Deleted, Restored: pc.Restored})
		if !t.isNew {
			st.Before[t.id] = t.before
			st.Missing[t.id] = t.missing
		}
		st.Expected[key], st.Names[key] = t.uris(), t.name
		out.Playlists = append(out.Playlists, pc)
	}
	warns := append(append([]Problem{}, c.plan.Warnings...), c.warns...)
	whole := func(code, msg string) {
		w := c.plan.NewProblem(code, "simulate", "", msg)
		w.Severity = "warning"
		warns = append(warns, w)
	}
	switch {
	case len(c.reqs) == 0:
		whole("plan_changes_nothing", "the plan changes nothing")
	case out.Progress.SpotifyRequests.Total > manyRequests:
		whole("many_requests", fmt.Sprintf("the plan makes %d Spotify requests (%d of them moves), from the quota every spindle command shares",
			out.Progress.SpotifyRequests.Total, moves))
	}
	planfile.Sort(warns)
	out.Warnings = make([]contract.Problem, len(warns))
	for i, w := range warns {
		out.Warnings[i] = w.Contract(c.opts.Source)
	}
	state, err := json.Marshal(st)
	if err != nil {
		return nil, err
	}
	if err := store.PruneChecks(ctx, c.db); err != nil {
		return nil, err
	}
	now := time.Now().UTC().Truncate(time.Second)
	out.CheckedAt, out.ExpiresAt = contract.Time(now), contract.Time(now.Add(CheckTTL))
	out.CheckID, err = store.InsertPlanLog(ctx, c.db, &store.PlanLog{Action: "check", Hash: out.PlanHash, Plan: document(c.plan),
		File: sourcePath(c.opts.Source), Status: "ok", State: string(state), Total: len(c.reqs), CreatedAt: now.Format(time.RFC3339)})
	return out, err
}

func sourcePath(s contract.PlanSource) string {
	if s.Path == nil {
		return ""
	}
	return *s.Path
}

// playlist is the diff of one playlist.
func (c *checker) playlist(t *target) CheckPlaylist {
	pc := CheckPlaylist{Key: PlaylistKey(t.key), Name: t.name, Created: t.isNew, AfterTrackCount: len(t.items),
		Added: []DiffEntry{}, Removed: []DiffEntry{}, Result: []DiffEntry{}, MoveCount: t.moves, Progress: progress(c.reqs, t.key)}
	pc.Deleted = t.removed && !t.wasRemoved
	pc.Restored = t.wasRemoved && !t.removed
	if !t.isNew {
		id, snap, n := t.id, t.before.Snapshot, len(t.start)
		pc.ID, pc.BaseSnapshotID, pc.BeforeTrackCount = &id, &snap, &n
	}
	pc.Changes = c.changes(t)
	kept := map[int]bool{}
	for j, it := range t.items {
		var src *source
		if it.orig < 0 {
			s := it.src
			src = &s
			pc.Added = append(pc.Added, c.entry(j, it.uri, src))
		} else {
			kept[it.orig] = true
		}
		pc.Result = append(pc.Result, c.entry(j, it.uri, src))
	}
	for j, it := range t.start {
		if !kept[j] {
			s := t.removedBy[j]
			pc.Removed = append(pc.Removed, c.entry(j, it.URI, &s))
		}
	}
	return pc
}

func (c *checker) changes(t *target) Changes {
	var ch Changes
	fromStr := func(s string) *string {
		if t.isNew {
			return nil
		}
		return &s
	}
	if t.nameBy != nil {
		ch.Name = &Change[string]{From: fromStr(t.before.Name), To: t.name, Source: t.nameBy.ptr, Why: t.nameBy.why}
	}
	if t.descriptionBy != nil && t.description != nil {
		ch.Description = &Change[string]{From: fromStr(t.before.Description), To: *t.description, Source: t.descriptionBy.ptr, Why: t.descriptionBy.why}
	}
	if t.publicBy != nil {
		to := t.public != nil && *t.public
		var from *bool
		if !t.isNew {
			from = t.before.Public
		}
		ch.Public = &Change[bool]{From: from, To: to, Source: t.publicBy.ptr, Why: t.publicBy.why}
	}
	return ch
}
