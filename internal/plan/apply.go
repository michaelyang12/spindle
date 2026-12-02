package plan

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/michaelyang12/spindle/internal/spotify"
	"github.com/michaelyang12/spindle/internal/store"
	"github.com/michaelyang12/spindle/internal/syncer"
)

// Applied is a plan that ran to the end.
type Applied struct {
	PlanID    int64             `json:"plan_id"`
	Hash      string            `json:"plan_hash"`
	Resumed   bool              `json:"resumed"`
	Requests  int               `json:"requests"`
	Playlists []AppliedPlaylist `json:"playlists"`
	Warnings  []string          `json:"warnings"`
}

type AppliedPlaylist struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	New      bool   `json:"new"`
	Snapshot string `json:"snapshot_id"`
	Tracks   int    `json:"tracks"`
}

// ApplyError is an apply that stopped part way. Rerunning plan apply
// resumes it while the playlists are as it left them.
type ApplyError struct {
	PlanID    int64
	Done      int
	Total     int
	Playlists []string
	Err       error
}

func (e *ApplyError) Error() string {
	return fmt.Sprintf("plan apply stopped after %d of %d Spotify requests: %v", e.Done, e.Total, e.Err)
}

func (e *ApplyError) Unwrap() error { return e.Err }

// Apply runs a checked plan: the requests its latest check recorded, after
// confirming each playlist still has the snapshot the check saw. An apply
// that stopped part way resumes from where it stopped. Afterwards every
// playlist is read back, stored as a snapshot tagged with the apply, and
// compared with the expected result.
func Apply(ctx context.Context, db *store.DB, api *spotify.Client, file string, p *Plan) (*Applied, error) {
	hash := p.Hash()
	check, err := store.LatestPlanLog(ctx, db, hash, "check")
	if err != nil {
		return nil, err
	}
	last, err := store.LatestPlanLog(ctx, db, hash, "apply")
	if err != nil {
		return nil, err
	}
	row, resumed := check, false
	switch {
	case last != nil && (check == nil || last.ID > check.ID) && last.Status == "ok":
		return nil, &StateError{Msg: fmt.Sprintf("this plan was already applied (plan %d, %s)", last.ID, last.FinishedAt),
			Fix: "spindle plan check " + store.ShellQuote(file), Note: "a new check shows what applying it again would change"}
	case last != nil && (check == nil || last.ID > check.ID):
		row, resumed = last, true
	case check == nil:
		return nil, &StateError{Msg: "this plan has not been checked (or it changed since its check)", Fix: "spindle plan check " + store.ShellQuote(file),
			Note: "plan apply runs exactly what plan check showed"}
	}
	var st State
	if err := json.Unmarshal([]byte(row.State), &st); err != nil {
		return nil, fmt.Errorf("plan_log %d: %w", row.ID, err)
	}
	a := &applier{db: db, api: api, st: &st}
	if err := a.verify(ctx, file, resumed); err != nil {
		return nil, err
	}
	state := func() string {
		b, _ := json.Marshal(st)
		return string(b)
	}
	id := row.ID
	done := row.Done
	if resumed {
		err = store.UpdatePlanLog(ctx, db, id, "running", state(), done, "")
	} else {
		done = 0
		id, err = store.InsertPlanLog(ctx, db, &store.PlanLog{Action: "apply", Hash: hash, Plan: p.Canonical(), File: file,
			Status: "running", State: state(), Total: len(st.Requests)})
	}
	if err != nil {
		return nil, err
	}
	a.planID = id
	for ; done < len(st.Requests); done++ {
		if err := a.do(ctx, st.Requests[done]); err != nil {
			if serr := store.UpdatePlanLog(ctx, db, id, "partial", state(), done, err.Error()); serr != nil {
				err = errors.Join(err, serr)
			}
			var rl *spotify.RateLimitError
			if errors.As(err, &rl) {
				err = errors.Join(err, syncer.RecordRateLimit(ctx, db, rl))
			} else {
				// Store what Spotify now has, so undo and the next check
				// start from it.
				for _, pid := range a.touched() {
					syncer.RefreshPlaylist(ctx, db, api, pid, "plan")
				}
			}
			return nil, &ApplyError{PlanID: id, Done: done, Total: len(st.Requests), Playlists: a.touched(), Err: err}
		}
		if err := store.UpdatePlanLog(ctx, db, id, "running", state(), done+1, ""); err != nil {
			return nil, err
		}
	}
	out := &Applied{PlanID: id, Hash: hash, Resumed: resumed, Requests: len(st.Requests), Warnings: []string{}, Playlists: []AppliedPlaylist{}}
	keys := slices.Sorted(maps.Keys(st.Expected))
	for _, key := range keys {
		pid, isNew := key, strings.HasPrefix(key, "new:")
		if isNew {
			pid = st.Created[key]
		}
		meta, err := syncer.RefreshPlaylist(ctx, db, api, pid, "plan")
		if err != nil {
			return nil, &ApplyError{PlanID: id, Done: done, Total: len(st.Requests), Playlists: a.touched(),
				Err: fmt.Errorf("every change was made, but reading %s back failed: %w", st.Names[key], err)}
		}
		if err := store.TagSnapshot(ctx, db, pid, meta.SnapshotID, id); err != nil {
			return nil, err
		}
		items, err := store.SnapshotItems(ctx, db, pid, meta.SnapshotID)
		if err != nil {
			return nil, err
		}
		got := make([]string, len(items))
		for i, it := range items {
			got[i] = it.URI
		}
		if !slices.Equal(got, st.Expected[key]) {
			out.Warnings = append(out.Warnings, fmt.Sprintf("%s does not match the plan's result (%d entries, %d expected); compare with spindle show playlist %s",
				meta.Name, len(got), len(st.Expected[key]), pid))
		}
		out.Playlists = append(out.Playlists, AppliedPlaylist{ID: pid, Name: meta.Name, New: isNew, Snapshot: meta.SnapshotID, Tracks: len(got)})
	}
	if err := store.UpdatePlanLog(ctx, db, id, "ok", state(), done, ""); err != nil {
		return nil, err
	}
	return out, nil
}

type applier struct {
	db     *store.DB
	api    *spotify.Client
	st     *State
	planID int64
}

func (a *applier) touched() []string {
	ids := slices.Collect(maps.Keys(a.st.Before))
	for _, id := range a.st.Created {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

// verify refuses to run when a playlist is no longer managed, or Spotify
// has a different snapshot than the check (or the stopped apply) left.
func (a *applier) verify(ctx context.Context, file string, resumed bool) error {
	for _, id := range a.touched() {
		info, err := store.GetPlaylistInfo(ctx, a.db, id)
		if err != nil {
			return err
		}
		if !info.Managed {
			return &StateError{Msg: fmt.Sprintf("%s (%s) is no longer managed", info.Name, id), Fix: "spindle playlist manage " + id}
		}
		want := a.st.Current[id]
		if want == "" {
			want = a.st.Before[id].Snapshot
		}
		meta, err := a.api.Playlist(ctx, id)
		if err != nil {
			return err
		}
		if meta.SnapshotID == want {
			continue
		}
		if resumed {
			return &StateError{Msg: fmt.Sprintf("%s changed since the stopped apply, so it cannot resume safely", info.Name),
				Fix:  "spindle undo " + id + " -o undo.json",
				Note: "undo writes a plan restoring the playlist as it was before; or write a new plan for the remaining changes"}
		}
		return &StateError{Msg: fmt.Sprintf("%s changed since plan check (in Spotify, or by another plan)", info.Name),
			Fix: "spindle plan check " + store.ShellQuote(file), Note: "check again to see the plan against the playlist as it is now"}
	}
	return nil
}

func (a *applier) do(ctx context.Context, r Request) error {
	id := r.Playlist
	if strings.HasPrefix(id, "new:") {
		id = a.st.Created[r.Playlist]
	}
	snap := a.st.Current[id]
	if snap == "" && id != "" {
		snap = a.st.Before[id].Snapshot
	}
	var next string
	var err error
	switch r.Kind {
	case "create":
		var pl *spotify.Playlist
		if pl, err = a.api.CreatePlaylist(ctx, *r.Name, *r.Description, r.Public); err != nil {
			return err
		}
		a.st.Created[r.Playlist], next, id = pl.ID, pl.SnapshotID, pl.ID
		err = a.db.Tx(ctx, func(tx *sql.Tx) error {
			if err := store.UpsertPlaylist(ctx, tx, pl); err != nil {
				return err
			}
			if err := store.MarkCreated(ctx, tx, pl.ID); err != nil {
				return err
			}
			if pl.SnapshotID == "" {
				return nil
			}
			if err := store.SaveSnapshot(ctx, tx, pl.ID, pl.SnapshotID, "plan", nil); err != nil {
				return err
			}
			return store.TagSnapshot(ctx, tx, pl.ID, pl.SnapshotID, a.planID)
		})
	case "add":
		next, err = a.api.AddItems(ctx, id, r.URIs, r.Position)
	case "remove":
		next, err = a.api.RemoveItems(ctx, id, r.URIs, snap)
	case "move":
		next, err = a.api.MoveItems(ctx, id, r.Move.Start, r.Move.InsertBefore, r.Move.Length, snap)
	case "details":
		if err = a.api.ChangeDetails(ctx, id, r.Name, r.Description); err == nil {
			var meta *spotify.Playlist
			if meta, err = a.api.Playlist(ctx, id); err == nil {
				next = meta.SnapshotID
			}
		}
	default:
		return fmt.Errorf("unknown request %q", r.Kind)
	}
	if next != "" {
		a.st.Current[id] = next
	}
	return err
}
