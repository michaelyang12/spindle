package plan

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/michaelyang12/spindle/internal/contract"
	"github.com/michaelyang12/spindle/internal/spotify"
	"github.com/michaelyang12/spindle/internal/store"
)

// ApplyResult is an apply's outcome: the data of urn:spindle:plan.apply:2.
// A stopped run carries the same data, with outcome stopped, in its
// ApplyError.
type ApplyResult struct {
	ApplyID               int64                  `json:"apply_id"`
	CheckID               *int64                 `json:"check_id"`
	Outcome               string                 `json:"outcome"`
	Status                string                 `json:"status"`
	PlanHash              string                 `json:"plan_hash"`
	Source                contract.PlanSource    `json:"source"`
	Description           *string                `json:"description"`
	StartedAt             string                 `json:"started_at"`
	FinishedAt            *string                `json:"finished_at"`
	Progress              contract.Progress      `json:"progress"`
	Unsure                bool                   `json:"unsure"`
	Playlists             []AppliedPlaylist      `json:"playlists"`
	SharedSpotifyRequests contract.DoneTotal     `json:"shared_spotify_requests"`
	Requests              contract.RequestCounts `json:"requests"`
	DurationMS            int64                  `json:"duration_ms"`
	Waits                 []ApplyWait            `json:"waits"`
	Warnings              []contract.Problem     `json:"warnings"`
}

// AppliedPlaylist is one playlist after the apply, keyed as in the check.
type AppliedPlaylist struct {
	Key        string            `json:"key"`
	ID         *string           `json:"id"`
	Name       string            `json:"name"`
	Created    bool              `json:"created"`
	Deleted    bool              `json:"deleted"`
	Restored   bool              `json:"restored"`
	Changed    bool              `json:"changed"`
	SnapshotID *string           `json:"snapshot_id"`
	TrackCount *int              `json:"track_count"`
	Progress   contract.Progress `json:"progress"`
}

// ApplyWait is a pause the apply made.
type ApplyWait struct {
	At          string  `json:"at"`
	PlaylistKey *string `json:"playlist_key"`
	Bucket      *string `json:"bucket"`
	Cause       string  `json:"cause"`
	HTTPStatus  *int    `json:"http_status"`
	WaitMS      int64   `json:"wait_ms"`
}

// run is what one invocation of Apply measures: when it started, the
// requests and waits the client had made by then, and which playlist each
// later wait was for.
type run struct {
	start  time.Time
	sent   contract.RequestCounts
	waits0 int
	marks  []waitMark
}

type waitMark struct {
	from int
	key  string
}

func newRun(api *spotify.Client) *run {
	r := &run{start: time.Now(), sent: sent(api)}
	if api != nil {
		r.waits0 = len(api.Waits())
	}
	return r
}

// mark attributes the client's waits from now on to the playlist key ("" for
// none).
func (a *applier) mark(key string) {
	if a.api != nil {
		a.run.marks = append(a.run.marks, waitMark{len(a.api.Waits()), key})
	}
}

func (a *applier) waits() []ApplyWait {
	out := []ApplyWait{}
	if a.api == nil {
		return out
	}
	all := a.api.Waits()
	for i := a.run.waits0; i < len(all); i++ {
		w := all[i]
		aw := ApplyWait{At: contract.Time(w.At), Cause: w.Cause, WaitMS: w.Duration.Milliseconds()}
		key := ""
		for _, m := range a.run.marks {
			if m.from <= i {
				key = m.key
			}
		}
		if key != "" {
			k := PlaylistKey(key)
			aw.PlaylistKey = &k
		}
		bucket := w.Bucket
		if w.Cause == "readback" {
			bucket = spotify.BucketPlaylists
		}
		if bucket != "" {
			aw.Bucket = &bucket
		}
		if w.HTTPStatus != 0 {
			s := w.HTTPStatus
			aw.HTTPStatus = &s
		}
		out = append(out, aw)
	}
	return out
}

// result is the apply as it stands. outcome is applied, resumed or
// stopped; read holds what finish read back of each playlist, by key.
func (a *applier) result(ctx context.Context, outcome string, read map[string]readBackInfo) (*ApplyResult, error) {
	reqs := a.st.Requests
	done := reqs[:a.done]
	out := &ApplyResult{ApplyID: a.planID, CheckID: nonZero(a.st.CheckID), Outcome: outcome, Status: "ok", PlanHash: a.hash, Source: a.source,
		Description: a.description, StartedAt: a.startedAt,
		Progress: contract.Progress{Steps: contract.DoneTotal{Done: a.done, Total: len(reqs)},
			SpotifyRequests: contract.DoneTotal{Done: Calls(done), Total: Calls(reqs)}},
		SharedSpotifyRequests: contract.DoneTotal{Done: sharedRequests(done), Total: sharedRequests(reqs)},
		Requests:              sent(a.api).Sub(a.run.sent), DurationMS: time.Since(a.run.start).Milliseconds(),
		Waits: a.waits(), Warnings: slices.Clone(a.warnings), Playlists: []AppliedPlaylist{}}
	if outcome == "stopped" {
		out.Status, out.Unsure = "stopped", a.st.Unsure
	} else {
		now := contract.Time(time.Now())
		out.FinishedAt = &now
	}
	if out.Warnings == nil {
		out.Warnings = []contract.Problem{}
	}
	for _, sp := range a.playlists() {
		ap := AppliedPlaylist{Key: PlaylistKey(sp.Key), Name: sp.Name, Created: sp.Created, Deleted: sp.Deleted, Restored: sp.Restored}
		if id := a.id(sp.Key); id != "" {
			ap.ID = &id
		}
		ap.Progress = progress(reqs, sp.Key)
		for _, r := range done {
			if r.Playlist == sp.Key {
				ap.Progress.Steps.Done++
				if !isLibrary(r) {
					ap.Progress.SpotifyRequests.Done++
					ap.Changed = true
				}
			}
		}
		if rb, ok := read[sp.Key]; ok {
			ap.SnapshotID = &rb.snapshot
			if rb.tracks >= 0 {
				n := rb.tracks
				ap.TrackCount = &n
			}
		}
		out.Playlists = append(out.Playlists, ap)
	}
	return out, nil
}

// readBackInfo is a playlist as finish read it: tracks is -1 when Spotify
// still served an older snapshot.
type readBackInfo struct {
	snapshot string
	tracks   int
}

// playlists are the check's playlists in its order. Applies recorded
// before spindle kept them list the playlists with requests, in request
// order, then the rest by key.
func (a *applier) playlists() []StatePlaylist {
	if len(a.st.Playlists) > 0 {
		return a.st.Playlists
	}
	var keys []string
	for _, r := range a.st.Requests {
		if !slices.Contains(keys, r.Playlist) {
			keys = append(keys, r.Playlist)
		}
	}
	for _, k := range slices.Sorted(maps.Keys(a.st.Expected)) {
		if !slices.Contains(keys, k) {
			keys = append(keys, k)
		}
	}
	out := make([]StatePlaylist, len(keys))
	for i, k := range keys {
		sp := StatePlaylist{Key: k, Name: a.st.Names[k], Created: strings.HasPrefix(k, "new:")}
		for _, r := range a.st.Requests {
			if r.Playlist == k {
				sp.Deleted = sp.Deleted || r.Kind == "delete"
				sp.Restored = sp.Restored || r.Kind == "restore"
			}
		}
		out[i] = sp
	}
	return out
}

// checkIDOf is the check an apply runs. Applies recorded before spindle kept
// it ran the newest check of their plan made before them.
func checkIDOf(ctx context.Context, db *store.DB, st *State, hash string, applyID int64) (int64, error) {
	if st.CheckID != 0 {
		return st.CheckID, nil
	}
	var id sql.NullInt64
	err := db.QueryRowContext(ctx, `SELECT max(id) FROM plan_log WHERE action = 'check' AND plan_hash = ? AND id < ?`, hash, applyID).Scan(&id)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	return id.Int64, nil
}

// startedAt converts a plan_log timestamp to the contract's form.
func startedAt(stored string) string {
	t, err := time.Parse(time.RFC3339, stored)
	if err != nil {
		return stored
	}
	return contract.Time(t)
}

func applyWarning(code, msg string, details map[string]any) contract.Problem {
	w := contract.NewWarning(contract.Code(code), msg)
	maps.Copy(w.Details, details)
	return w
}

func (a *applier) warn(code string, key string, msg string) {
	a.warnings = append(a.warnings, applyWarning(code, msg, map[string]any{"playlist_key": PlaylistKey(key)}))
}

// nonZero is id, or nil for 0.
func nonZero(id int64) *int64 {
	if id == 0 {
		return nil
	}
	return &id
}
