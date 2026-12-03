package plan

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/michaelyang12/spindle/internal/store"
)

// UndoInfo describes what an undo plan restores for one playlist.
type UndoInfo struct {
	PlaylistID string `json:"playlist_id"`
	Playlist   string `json:"playlist"`
	// ToSnapshot is the Spotify snapshot the playlist had before the apply
	// being undone; empty when undoing a playlist that apply created, which
	// is deleted.
	ToSnapshot string `json:"to_snapshot"`
	// FromPlan is the apply being undone.
	FromPlan int64 `json:"from_plan"`
	Removes  int   `json:"removes"`
	Adds     int   `json:"adds"`
	Reorder  bool  `json:"reorder"`
	Rename   bool  `json:"rename"`
	// Restore brings back a playlist the apply deleted; Delete deletes one
	// it created or restored.
	Restore bool `json:"restore"`
	Delete  bool `json:"delete"`
	// Later lists applies after FromPlan that changed this playlist too:
	// restoring it to before FromPlan discards their changes to it as well.
	Later []int64 `json:"later_applies"`
	// Skipped lists local files the playlist lost; they cannot be re-added.
	Skipped []string `json:"skipped"`
	// KeptCopies lists local files the playlist has more copies of than it
	// had before: Spotify removes every copy of a URI, and they cannot be
	// re-added, so the extra copies stay.
	KeptCopies []string `json:"kept_copies"`
}

func (u UndoInfo) changes() bool {
	return u.Removes+u.Adds > 0 || u.Reorder || u.Rename || u.Restore || u.Delete
}

// Changed lists the playlists an apply made requests to, in request order.
// The request a stopped apply failed on counts when Spotify may have made
// it, as does the next request of an apply that never finished recording
// (status running: it crashed, or is running now). For a batch of deletes
// or restores, that is the whole batch.
func Changed(st *State, done int, status string) []string {
	upto := done
	if (status == "running" || status == "partial" && st.Unsure) && done < len(st.Requests) {
		upto += LibraryRun(st.Requests, done)
	}
	var ids []string
	for _, r := range st.Requests[:min(upto, len(st.Requests))] {
		id := r.Playlist
		if strings.HasPrefix(id, "new:") {
			id = st.Created[id]
		}
		if id != "" && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	return ids
}

func loadState(l *store.PlanLog) (*State, error) {
	var st State
	if err := json.Unmarshal([]byte(l.State), &st); err != nil {
		return nil, fmt.Errorf("plan_log %d: %w", l.ID, err)
	}
	return &st, nil
}

// Undo builds a plan restoring one playlist to how it was before the latest
// plan apply that changed it (name and description too), from the track list
// that apply recorded. The stored copy should be fresh.
func Undo(ctx context.Context, db *store.DB, playlistID string) (*Plan, []UndoInfo, error) {
	info, err := store.GetPlaylistInfo(ctx, db, playlistID)
	if err != nil {
		return nil, nil, err
	}
	applies, err := store.PlanApplies(ctx, db)
	if err != nil {
		return nil, nil, err
	}
	for _, l := range applies {
		st, err := loadState(&l)
		if err != nil {
			return nil, nil, err
		}
		if !slices.Contains(Changed(st, l.Done, l.Status), info.ID) {
			continue
		}
		ops, u, err := restoreFrom(ctx, db, info, l.ID, st)
		if err != nil {
			return nil, nil, err
		}
		if !u.changes() {
			return nil, nil, &StateError{Code: "nothing_to_undo", Msg: fmt.Sprintf("%s already matches how it was before plan %d; nothing to undo, so no plan was written", info.Name, l.ID),
				Fix: "spindle plan log --applies"}
		}
		desc := fmt.Sprintf("undo: restore %s (%s) to before plan %d", info.Name, info.ID, l.ID)
		if u.ToSnapshot == "" {
			desc = fmt.Sprintf("undo: delete %s (%s), which plan %d created", info.Name, info.ID, l.ID)
		}
		return &Plan{Description: &desc, Ops: ops}, []UndoInfo{u}, nil
	}
	return nil, nil, &StateError{Code: "no_apply_changed_playlist", Msg: fmt.Sprintf("no plan apply changed %s, so there is nothing to undo", info.Name),
		Fix: "spindle plan log --applies"}
}

// AppliedPlaylists lists the playlists a plan apply changed, so they can
// be refreshed before UndoApply.
func AppliedPlaylists(ctx context.Context, db *store.DB, planID int64) ([]string, error) {
	l, err := store.GetPlanLog(ctx, db, planID)
	if err != nil {
		return nil, &StateError{Code: "not_found", Msg: fmt.Sprintf("there is no plan %d", planID), Fix: "spindle plan log", Err: err}
	}
	if l.Action != "apply" {
		return nil, &StateError{Code: "usage", Msg: fmt.Sprintf("plan %d is a check, not an apply", planID), Fix: "spindle plan log --applies"}
	}
	st, err := loadState(l)
	if err != nil {
		return nil, err
	}
	ids := Changed(st, l.Done, l.Status)
	if len(ids) == 0 {
		return nil, &StateError{Code: "nothing_to_undo", Msg: fmt.Sprintf("plan %d changed no playlist", planID), Fix: "spindle plan log --applies"}
	}
	return ids, nil
}

// UndoApply builds a plan restoring every playlist a plan apply changed to
// how it was before that apply. Later applies that changed the same
// playlists are listed in each UndoInfo: their changes are undone too.
func UndoApply(ctx context.Context, db *store.DB, planID int64) (*Plan, []UndoInfo, error) {
	ids, err := AppliedPlaylists(ctx, db, planID)
	if err != nil {
		return nil, nil, err
	}
	l, err := store.GetPlanLog(ctx, db, planID)
	if err != nil {
		return nil, nil, err
	}
	st, err := loadState(l)
	if err != nil {
		return nil, nil, err
	}
	applies, err := store.PlanApplies(ctx, db)
	if err != nil {
		return nil, nil, err
	}
	p := &Plan{}
	var infos []UndoInfo
	var names []string
	later := map[string][]int64{}
	for _, id := range ids {
		info, err := store.GetPlaylistInfo(ctx, db, id)
		if err != nil {
			return nil, nil, err
		}
		ops, u, err := restoreFrom(ctx, db, info, planID, st)
		if err != nil {
			return nil, nil, err
		}
		if u.Later, err = laterApplies(applies, planID, id); err != nil {
			return nil, nil, err
		}
		if len(u.Later) > 0 {
			later[info.Name] = u.Later
		}
		if u.changes() {
			p.Ops = append(p.Ops, ops...)
			names = append(names, info.Name)
		}
		infos = append(infos, u)
	}
	if err := laterPolicy(planID, later); err != nil {
		return nil, nil, err
	}
	if len(p.Ops) == 0 {
		return nil, nil, &StateError{Code: "nothing_to_undo", Msg: fmt.Sprintf("the playlists plan %d changed already match how they were before it; nothing to undo, so no plan was written", planID),
			Fix: "spindle plan log --applies"}
	}
	p.Ops = joinDeletes(p.Ops)
	desc := fmt.Sprintf("undo plan %d: restore %s to before it", planID, strings.Join(names, ", "))
	p.Description = &desc
	return p, infos, nil
}

// joinDeletes merges each run of adjacent delete ops into one op listing
// its playlists, which reads as the single batch apply sends.
func joinDeletes(ops []Op) []Op {
	var out []Op
	for _, o := range ops {
		if o.Op != "delete" || len(out) == 0 || out[len(out)-1].Op != "delete" {
			out = append(out, o)
			continue
		}
		last := out[len(out)-1]
		out[len(out)-1] = Op{Op: "delete", Playlists: append(slices.Clone(last.Refs()), o.Refs()...)}
	}
	return out
}

// laterApplies returns the applies after planID that changed playlistID,
// oldest first. applies is every apply, newest first (store.PlanApplies).
func laterApplies(applies []store.PlanLog, planID int64, playlistID string) ([]int64, error) {
	later := []int64{}
	for _, l := range slices.Backward(applies) {
		if l.ID <= planID {
			continue
		}
		st, err := loadState(&l)
		if err != nil {
			return nil, err
		}
		if slices.Contains(Changed(st, l.Done, l.Status), playlistID) {
			later = append(later, l.ID)
		}
	}
	return later, nil
}

// laterPolicy decides what undo --plan does when later applies also changed
// playlists it restores. later maps each such playlist's name to those
// applies' IDs (oldest first); it is empty when nothing came after. Restoring
// to before planID loses the later applies' changes to these playlists (and
// any edits made in the Spotify app since). Return nil to go ahead, which
// writes the plan and lists the later applies; return an error, typically a
// *StateError with a Fix command, to refuse.
func laterPolicy(planID int64, later map[string][]int64) error {
	// Warn rather than refuse: nothing changes until the user reviews the
	// undo plan's check diff, which shows every track the later applies'
	// changes would lose, and rolling back past several applies is a
	// legitimate request.
	return nil
}

// restoreFrom returns the ops restoring a playlist to how it was before the
// apply planID, whose state is st. A playlist that apply created is
// deleted, as is one it restored; one it deleted is restored first.
func restoreFrom(ctx context.Context, db *store.DB, info store.PlaylistInfo, planID int64, st *State) ([]Op, UndoInfo, error) {
	b, existed := st.Before[info.ID]
	inLibrary := info.RemovedAt == ""
	if !existed || b.Removed {
		u := UndoInfo{PlaylistID: info.ID, Playlist: info.Name, FromPlan: planID, Later: []int64{}, Skipped: []string{}, KeptCopies: []string{},
			ToSnapshot: b.Snapshot, Delete: inLibrary}
		if !inLibrary {
			return nil, u, nil
		}
		return []Op{{Op: "delete", Playlist: info.ID}}, u, nil
	}
	if b.Items == nil {
		return nil, UndoInfo{}, &StateError{Code: "conflict", Msg: fmt.Sprintf("plan %d recorded no track list for %s (it predates spindle keeping one), so it cannot be undone", planID, info.Name),
			Fix: "spindle plan log --applies"}
	}
	ops, u, err := restore(ctx, db, info, b.Items, &b)
	u.FromPlan, u.Later, u.ToSnapshot = planID, []int64{}, b.Snapshot
	if err == nil && !inLibrary {
		// Restored first: check refuses other ops on a deleted playlist.
		// A delete leaves visibility alone, so the restore does too.
		ops, u.Restore = append([]Op{{Op: "restore", Playlist: info.ID}}, ops...), true
	}
	return ops, u, err
}

// restore returns the ops that turn the playlist's stored current items
// into target, and its name and description into before's.
func restore(ctx context.Context, db *store.DB, info store.PlaylistInfo, target []string, before *Before) ([]Op, UndoInfo, error) {
	u := UndoInfo{PlaylistID: info.ID, Playlist: info.Name, Skipped: []string{}, KeptCopies: []string{}}
	current, err := store.PlaylistItems(ctx, db, info.ID)
	if err != nil {
		return nil, u, err
	}
	cur := make([]string, len(current))
	for i, it := range current {
		cur[i] = it.URI
	}
	// Local files cannot be added back, and removing one removes every
	// copy: keep as many copies as there were, or as remain if that is
	// fewer, and any extra copies next to the last one.
	curN := counts(cur)
	targetN := counts(target)
	want := []string{}
	localN := map[string]int{}
	for _, x := range target {
		if !isLocal(x) {
			want = append(want, x)
			continue
		}
		localN[x]++
		if localN[x] > curN[x] {
			u.Skipped = append(u.Skipped, x)
			continue
		}
		want = append(want, x)
		if localN[x] == targetN[x] && curN[x] > targetN[x] {
			for range curN[x] - targetN[x] {
				want = append(want, x)
			}
			u.KeptCopies = append(u.KeptCopies, x)
		}
	}
	drop, add := SetDiff(cur, want)
	u.Removes, u.Adds = len(drop), len(add)
	gone := map[string]bool{}
	for _, d := range drop {
		gone[d] = true
	}
	after := slices.DeleteFunc(slices.Clone(cur), func(x string) bool { return gone[x] })
	u.Reorder = !slices.Equal(append(after, add...), want)
	var ops []Op
	if u.Removes+u.Adds > 0 || u.Reorder {
		ops = append(ops, Op{Op: "set", Playlist: info.ID, Tracks: want})
	}
	if before != nil && (before.Name != info.Name || before.Description != info.Description) {
		op := Op{Op: "rename", Playlist: info.ID}
		if before.Name != info.Name {
			op.Name = before.Name
		}
		if before.Description != info.Description {
			op.Description = &before.Description
		}
		ops = append(ops, op)
		u.Rename = true
	}
	return ops, u, nil
}
