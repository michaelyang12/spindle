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
	// ToSnapshot is the stored snapshot restored; empty when undoing a
	// playlist spindle created, which is emptied.
	ToSnapshot string `json:"to_snapshot"`
	CapturedAt string `json:"captured_at,omitempty"`
	// FromPlan is the apply being undone, unless a snapshot was picked.
	FromPlan int64 `json:"from_plan,omitempty"`
	Removes  int   `json:"removes"`
	Adds     int   `json:"adds"`
	Reorder  bool  `json:"reorder"`
	Rename   bool  `json:"rename"`
	// Skipped lists local files the playlist lost; they cannot be re-added.
	Skipped []string `json:"skipped"`
	// KeptCopies lists local files the playlist has more copies of than the
	// snapshot: Spotify removes every copy of a URI, and they cannot be
	// re-added, so the extra copies stay.
	KeptCopies []string `json:"kept_copies"`
}

func (u UndoInfo) changes() bool { return u.Removes+u.Adds > 0 || u.Reorder || u.Rename }

// Changed lists the playlists an apply made requests to, in request order.
// The request a stopped apply failed on counts when Spotify may have made
// it, as does the next request of an apply that never finished recording
// (status running: it crashed, or is running now).
func Changed(st *State, done int, status string) []string {
	upto := done
	if (status == "running" || status == "partial" && st.Unsure) && done < len(st.Requests) {
		upto++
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

// Undo builds a plan restoring one playlist: to how it was before the
// latest plan apply that changed it (name and description too), or to a
// stored snapshot (to: an ID or prefix). The stored copy should be fresh.
func Undo(ctx context.Context, db *store.DB, playlistID, to string) (*Plan, []UndoInfo, error) {
	info, err := store.GetPlaylistInfo(ctx, db, playlistID)
	if err != nil {
		return nil, nil, err
	}
	var before *Before
	var target []store.StoredItem
	var fromPlan int64
	snap := ""
	if to != "" {
		if snap, err = store.FindSnapshot(ctx, db, info.ID, to); err != nil {
			return nil, nil, &StateError{Msg: fmt.Sprintf("no single stored snapshot of %s matches %q: %v", info.Name, to, err),
				Fix: "spindle playlist history " + info.ID, Err: err}
		}
		if target, err = store.SnapshotItems(ctx, db, info.ID, snap); err != nil {
			return nil, nil, err
		}
	} else {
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
			fromPlan = l.ID
			if b, ok := st.Before[info.ID]; ok {
				before, snap = &b, b.Snapshot
				target, err = store.SnapshotItems(ctx, db, info.ID, b.Snapshot)
				if err != nil {
					return nil, nil, err
				}
			} else {
				target = []store.StoredItem{}
			}
			break
		}
		if fromPlan == 0 {
			return nil, nil, &StateError{Msg: fmt.Sprintf("no plan apply changed %s; pick a stored snapshot with --to", info.Name),
				Fix: "spindle playlist history " + info.ID}
		}
	}
	ops, u, err := restore(ctx, db, info, snap, target, before)
	if err != nil {
		return nil, nil, err
	}
	u.FromPlan = fromPlan
	if !u.changes() {
		what := "snapshot " + snap
		if snap == "" {
			what = "how spindle created it (empty)"
		}
		return nil, nil, &StateError{Msg: fmt.Sprintf("%s already matches %s; nothing to undo, so no plan was written", info.Name, what),
			Fix: "spindle playlist history " + info.ID, Note: "pick another snapshot with --to"}
	}
	desc := fmt.Sprintf("undo: restore %s (%s) to snapshot %s", info.Name, info.ID, snap)
	switch {
	case snap == "":
		desc = fmt.Sprintf("undo: empty %s (%s), which plan %d created", info.Name, info.ID, fromPlan)
	case fromPlan != 0:
		desc += fmt.Sprintf(", before plan %d", fromPlan)
	}
	return &Plan{Description: desc, Ops: ops}, []UndoInfo{u}, nil
}

// AppliedPlaylists lists the playlists a plan apply changed, so they can
// be refreshed before UndoApply.
func AppliedPlaylists(ctx context.Context, db *store.DB, planID int64) ([]string, error) {
	l, err := store.GetPlanLog(ctx, db, planID)
	if err != nil {
		return nil, &StateError{Msg: fmt.Sprintf("there is no plan %d", planID), Fix: "spindle plan log", Err: err}
	}
	if l.Action != "apply" {
		return nil, &StateError{Msg: fmt.Sprintf("plan %d is a check, not an apply", planID), Fix: "spindle plan log --applies"}
	}
	st, err := loadState(l)
	if err != nil {
		return nil, err
	}
	ids := Changed(st, l.Done, l.Status)
	if len(ids) == 0 {
		return nil, &StateError{Msg: fmt.Sprintf("plan %d changed no playlist", planID), Fix: "spindle plan log --applies"}
	}
	return ids, nil
}

// UndoApply builds a plan restoring every playlist a plan apply changed to
// how it was before that apply (later changes to them are undone too).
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
	p := &Plan{}
	var infos []UndoInfo
	var names []string
	for _, id := range ids {
		info, err := store.GetPlaylistInfo(ctx, db, id)
		if err != nil {
			return nil, nil, err
		}
		var before *Before
		target, snap := []store.StoredItem{}, ""
		if b, ok := st.Before[id]; ok {
			before, snap = &b, b.Snapshot
			if target, err = store.SnapshotItems(ctx, db, id, b.Snapshot); err != nil {
				return nil, nil, err
			}
		}
		ops, u, err := restore(ctx, db, info, snap, target, before)
		if err != nil {
			return nil, nil, err
		}
		u.FromPlan = planID
		if u.changes() {
			p.Ops = append(p.Ops, ops...)
			names = append(names, info.Name)
		}
		infos = append(infos, u)
	}
	if len(p.Ops) == 0 {
		return nil, nil, &StateError{Msg: fmt.Sprintf("the playlists plan %d changed already match how they were before it; nothing to undo, so no plan was written", planID),
			Fix: "spindle plan log --applies"}
	}
	p.Description = fmt.Sprintf("undo plan %d: restore %s to before it", planID, strings.Join(names, ", "))
	return p, infos, nil
}

// restore returns the ops that turn the playlist's stored current items
// into target, and its name and description into before's.
func restore(ctx context.Context, db *store.DB, info store.PlaylistInfo, snap string, target []store.StoredItem, before *Before) ([]Op, UndoInfo, error) {
	u := UndoInfo{PlaylistID: info.ID, Playlist: info.Name, ToSnapshot: snap, Skipped: []string{}, KeptCopies: []string{}}
	if snap != "" {
		hist, err := store.PlaylistHistory(ctx, db, info.ID, 0, "")
		if err != nil {
			return nil, u, err
		}
		for _, s := range hist.Items {
			if s.SnapshotID == snap {
				u.CapturedAt = s.CapturedAt
			}
		}
	}
	current, err := store.SnapshotItems(ctx, db, info.ID, info.SnapshotID)
	if err != nil {
		return nil, u, err
	}
	cur := make([]string, len(current))
	for i, it := range current {
		cur[i] = it.URI
	}
	// Local files cannot be added back, and removing one removes every
	// copy: keep as many copies as the snapshot had, or as remain if that
	// is fewer, and any extra copies next to the last one.
	curN := counts(cur)
	targetN := map[string]int{}
	for _, it := range target {
		targetN[it.URI]++
	}
	want := []string{}
	localN := map[string]int{}
	for _, it := range target {
		x := it.URI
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
