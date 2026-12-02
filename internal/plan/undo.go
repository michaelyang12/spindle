package plan

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/michaelyang12/spindle/internal/store"
)

// UndoInfo describes the plan Undo wrote.
type UndoInfo struct {
	PlaylistID string `json:"playlist_id"`
	Playlist   string `json:"playlist"`
	// ToSnapshot is the stored snapshot restored; empty when undoing a
	// playlist spindle created, which is emptied.
	ToSnapshot string `json:"to_snapshot"`
	CapturedAt string `json:"captured_at,omitempty"`
	// FromPlan is the apply being undone, when no --to was given.
	FromPlan int64    `json:"from_plan,omitempty"`
	Removes  int      `json:"removes"`
	Adds     int      `json:"adds"`
	Reorder  bool     `json:"reorder"`
	Rename   bool     `json:"rename"`
	Skipped  []string `json:"skipped"`
}

// Undo builds a plan that restores a playlist to a stored snapshot: by
// default the one before the latest plan apply that changed it (with its
// name and description), or to, a snapshot ID or prefix. The playlist's
// stored copy should be fresh. Local files missing from the playlist cannot
// be added back and are listed in Skipped.
func Undo(ctx context.Context, db *store.DB, playlistID, to string) (*Plan, *UndoInfo, error) {
	info, err := store.GetPlaylistInfo(ctx, db, playlistID)
	if err != nil {
		return nil, nil, err
	}
	u := &UndoInfo{PlaylistID: info.ID, Playlist: info.Name, Skipped: []string{}}
	var before *Before
	var target []store.StoredItem
	if to != "" {
		if u.ToSnapshot, err = store.FindSnapshot(ctx, db, info.ID, to); err != nil {
			return nil, nil, err
		}
	} else {
		applies, err := store.PlanApplies(ctx, db)
		if err != nil {
			return nil, nil, err
		}
		for _, l := range applies {
			var st State
			if err := json.Unmarshal([]byte(l.State), &st); err != nil {
				return nil, nil, fmt.Errorf("plan_log %d: %w", l.ID, err)
			}
			if b, ok := st.Before[info.ID]; ok {
				before, u.ToSnapshot, u.FromPlan = &b, b.Snapshot, l.ID
				break
			}
			created := false
			for _, id := range st.Created {
				created = created || id == info.ID
			}
			if created {
				u.FromPlan = l.ID
				target = []store.StoredItem{}
				break
			}
		}
		if u.FromPlan == 0 {
			return nil, nil, &StateError{Msg: fmt.Sprintf("no plan apply changed %s; pick a stored snapshot with --to", info.Name),
				Fix: "spindle playlist history " + info.ID}
		}
	}
	if target == nil {
		if target, err = store.SnapshotItems(ctx, db, info.ID, u.ToSnapshot); err != nil {
			return nil, nil, err
		}
		hist, err := store.PlaylistHistory(ctx, db, info.ID, 0, "")
		if err != nil {
			return nil, nil, err
		}
		for _, s := range hist.Items {
			if s.SnapshotID == u.ToSnapshot {
				u.CapturedAt = s.CapturedAt
			}
		}
	}
	current, err := store.SnapshotItems(ctx, db, info.ID, info.SnapshotID)
	if err != nil {
		return nil, nil, err
	}
	cur, want := uriList(current), uriList(target)
	curCount, wantCount := counts(cur), counts(want)

	p := &Plan{}
	var drop []string
	for _, x := range cur {
		if curCount[x] > wantCount[x] && !slices.Contains(drop, x) {
			drop = append(drop, x)
		}
	}
	if len(drop) > 0 {
		p.Ops = append(p.Ops, Op{Op: "remove", Playlist: info.ID, Tracks: drop})
	}
	kept := slices.DeleteFunc(slices.Clone(cur), func(x string) bool { return slices.Contains(drop, x) })
	have := counts(kept)
	var add []string
	dup := false
	for _, x := range want {
		if have[x] > 0 {
			have[x]--
			continue
		}
		if strings.HasPrefix(x, "spotify:local:") {
			u.Skipped = append(u.Skipped, x)
			continue
		}
		dup = dup || slices.Contains(add, x) || slices.Contains(kept, x)
		add = append(add, x)
	}
	if len(add) > 0 {
		p.Ops = append(p.Ops, Op{Op: "add", Playlist: info.ID, Tracks: add, AllowDuplicates: dup})
	}
	result := append(kept, add...)
	order := slices.DeleteFunc(slices.Clone(want), func(x string) bool { return slices.Contains(u.Skipped, x) })
	if !slices.Equal(result, order) {
		p.Ops = append(p.Ops, Op{Op: "reorder", Playlist: info.ID, Tracks: order})
		u.Reorder = true
	}
	if before != nil && (before.Name != info.Name || before.Description != info.Description) {
		op := Op{Op: "rename", Playlist: info.ID}
		if before.Name != info.Name {
			op.Name = before.Name
		}
		if before.Description != info.Description {
			op.Description = &before.Description
		}
		p.Ops = append(p.Ops, op)
		u.Rename = true
	}
	u.Removes, u.Adds = len(drop), len(add)
	what := "snapshot " + u.ToSnapshot
	if u.ToSnapshot == "" {
		what = "empty, as spindle created it"
	}
	p.Description = fmt.Sprintf("undo: restore %s (%s) to %s", info.Name, info.ID, what)
	if u.FromPlan != 0 {
		p.Description += fmt.Sprintf(", before plan %d", u.FromPlan)
	}
	return p, u, nil
}

func uriList(items []store.StoredItem) []string {
	out := make([]string, len(items))
	for i, it := range items {
		out[i] = it.URI
	}
	return out
}

func counts(xs []string) map[string]int {
	m := map[string]int{}
	for _, x := range xs {
		m[x]++
	}
	return m
}
