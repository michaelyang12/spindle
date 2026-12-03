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
	"time"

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
	Changed  bool   `json:"changed"`
	Snapshot string `json:"snapshot_id"`
	Tracks   int    `json:"tracks"`
	// Removed: not in the library after the apply (deleted).
	Removed bool `json:"removed,omitempty"`
}

// ApplyError is an apply that stopped part way. Rerunning plan apply
// resumes it while the playlists are as it left them.
type ApplyError struct {
	PlanID int64
	// Done and Total count Spotify requests (see Calls), not plan steps.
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
// confirming each playlist still has the content the check saw. An apply
// that stopped part way resumes where it stopped, after working out from
// the playlists' content whether the request it stopped on was made.
// Afterwards every changed playlist is read back, stored as its current
// contents, and compared with the expected result. The apply's plan_log row
// keeps each playlist's contents from before it, for undo.
// ApplyOptions adjusts Apply. ResendCreate sends again a create whose
// outcome is unknown when no playlist it may have made can be found.
type ApplyOptions struct {
	ResendCreate bool
}

func Apply(ctx context.Context, db *store.DB, api *spotify.Client, file string, p *Plan, opts ApplyOptions) (*Applied, error) {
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
		return nil, &StateError{Code: "conflict", Msg: fmt.Sprintf("this plan was already applied (plan %d, %s)", last.ID, last.FinishedAt),
			Fix: "spindle plan check " + store.ShellQuote(file), Note: "a new check shows what applying it again would change"}
	case last != nil && (check == nil || last.ID > check.ID):
		row, resumed = last, true
	case check == nil:
		return nil, &StateError{Code: "not_checked", Msg: "this plan has not been checked (or it changed since its check)", Fix: "spindle plan check " + store.ShellQuote(file),
			Note: "plan apply runs exactly what plan check showed"}
	}
	st, err := loadState(row)
	if err != nil {
		return nil, err
	}
	if !resumed {
		st.CheckID = row.ID
	}
	a := &applier{db: db, api: api, st: st, file: file, resumed: resumed, resendCreate: opts.ResendCreate, bg: context.WithoutCancel(ctx)}
	if resumed {
		a.done = row.Done
	}
	if err := a.verify(ctx); err != nil {
		return nil, err
	}
	if resumed {
		a.planID = row.ID
		err = a.save("running", "")
	} else {
		a.planID, err = store.InsertPlanLog(ctx, db, &store.PlanLog{Action: "apply", Hash: hash, Plan: document(p), File: file,
			Status: "running", State: a.state(), Total: len(st.Requests)})
	}
	if err != nil {
		return nil, err
	}
	for a.done < len(st.Requests) {
		if err := ctx.Err(); err != nil {
			// Interrupted between requests: nothing is in flight.
			st.Unsure = false
			return nil, a.fail(err)
		}
		r := st.Requests[a.done]
		st.Unsure = false
		if r.Kind == "create" {
			// Saved before sending, so a crash leaves the create marked as
			// possibly made and a resume looks for the playlist.
			st.Pending, st.Unsure = r.Playlist, true
			if err := a.save("running", ""); err != nil {
				return nil, a.fail(err)
			}
		}
		// Consecutive deletes (or restores) go to Spotify together.
		n := LibraryRun(st.Requests, a.done)
		if isLibrary(r) {
			err = a.setInLibrary(ctx, a.done, n)
		} else {
			err = a.do(ctx, r)
		}
		if err != nil {
			return nil, a.stop(ctx, err)
		}
		st.Unsure = false
		a.done += n
		if err := a.save("running", ""); err != nil {
			return nil, a.fail(err)
		}
	}
	return a.finish(ctx, hash)
}

type applier struct {
	db           *store.DB
	api          *spotify.Client
	st           *State
	file         string
	resumed      bool
	resendCreate bool
	planID       int64
	done         int
	// bg outlives an interrupt, so bookkeeping after a write is kept.
	bg context.Context
}

func (a *applier) state() string {
	b, _ := json.Marshal(a.st)
	return string(b)
}

func (a *applier) save(status, errText string) error {
	return store.UpdatePlanLog(a.bg, a.db, a.planID, status, a.state(), a.done, errText)
}

// fail wraps an error in an ApplyError after recording it.
func (a *applier) fail(err error) error {
	if serr := a.save("partial", err.Error()); serr != nil {
		err = errors.Join(err, serr)
	}
	return &ApplyError{PlanID: a.planID, Done: Calls(a.st.Requests[:a.done]), Total: Calls(a.st.Requests), Playlists: a.touched(), Err: err}
}

// stop records an apply that stopped on err. After an error other than a
// rate limit or an interrupt, the playlists are stored as Spotify has them.
func (a *applier) stop(ctx context.Context, err error) error {
	var rl *spotify.RateLimitError
	var ae *spotify.APIError
	a.st.Unsure = !errors.As(err, &rl) && !(errors.As(err, &ae) && ae.Status >= 400 && ae.Status < 500)
	switch {
	case errors.As(err, &rl):
		err = errors.Join(err, syncer.RecordRateLimit(a.bg, a.db, rl))
	case ctx.Err() == nil:
		syncer.RefreshPlaylists(ctx, a.db, a.api, a.touched())
	}
	return a.fail(err)
}

func (a *applier) id(key string) string {
	if strings.HasPrefix(key, "new:") {
		return a.st.Created[key]
	}
	return key
}

func (a *applier) touched() []string {
	ids := slices.Collect(maps.Keys(a.st.Before))
	for _, id := range a.st.Created {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

func (a *applier) snapshot(id string) string {
	if s := a.st.Current[id]; s != "" {
		return s
	}
	return a.st.Before[id].Snapshot
}

// replay returns a playlist's entries after the first upto requests, from
// its entries before the plan.
func (a *applier) replay(id string, upto int) ([]string, error) {
	items := []string{}
	if b, ok := a.st.Before[id]; ok {
		if b.Items == nil {
			return nil, &StateError{Code: "conflict", Msg: fmt.Sprintf("this plan's check recorded no track list for %s (it predates spindle keeping one)", b.Name),
				Fix: "spindle plan check " + store.ShellQuote(a.file), Note: "check the plan again"}
		}
		items = append(items, b.Items...)
	}
	for _, r := range a.st.Requests[:upto] {
		if a.id(r.Playlist) != id {
			continue
		}
		switch r.Kind {
		case "add":
			at := len(items)
			if r.Position != nil {
				at = min(*r.Position, len(items))
			}
			items = slices.Insert(items, at, r.URIs...)
		case "remove":
			items = slices.DeleteFunc(items, func(u string) bool { return slices.Contains(r.URIs, u) })
		case "move":
			items = ApplyMove(items, *r.Move)
		}
	}
	return items, nil
}

// verify refuses to run when a playlist is no longer managed, or its
// content is not what the check (or the stopped apply) left. When a
// stopped apply's last request turns out to have been made, it counts as
// done. It also adopts or retries a create whose answer was lost, and
// refuses creates whose name is taken by now.
func (a *applier) verify(ctx context.Context) error {
	if err := a.pendingCreate(ctx); err != nil {
		return err
	}
	metas, err := syncer.PlaylistMetas(ctx, a.db, a.api, a.touched())
	if err != nil {
		return err
	}
	for _, id := range a.touched() {
		info, err := store.GetPlaylistInfo(ctx, a.db, id)
		if err != nil {
			return err
		}
		switch {
		case !info.Managed:
			return &StateError{Code: "not_managed", Msg: fmt.Sprintf("%s (%s) is no longer managed", info.Name, id), Fix: "spindle playlist manage " + id,
				Note: "opting it back in is the user's decision"}
		case info.RemovedAt != "" && !a.changesLibrary(id):
			return &StateError{Code: "playlist_not_in_library", Msg: fmt.Sprintf("%s (%s) is no longer in your library", info.Name, id), Fix: "spindle plan check " + store.ShellQuote(a.file)}
		}
		if metas[id].SnapshotID == a.snapshot(id) {
			continue
		}
		if err := a.reconcile(ctx, id, info.Name); err != nil {
			return err
		}
	}
	return a.checkCreates(ctx)
}

// reconcile accepts a playlist whose snapshot changed when its entries are
// still what the apply expects at this point, or what the request it
// stopped on would have made them.
func (a *applier) reconcile(ctx context.Context, id, name string) error {
	meta, err := syncer.RefreshPlaylist(ctx, a.db, a.api, id)
	if err != nil {
		return err
	}
	stored, err := store.PlaylistItems(ctx, a.db, id)
	if err != nil {
		return err
	}
	live := make([]string, len(stored))
	for i, it := range stored {
		live[i] = it.URI
	}
	// Unavailable entries are not in live but hold positions, so a change
	// in their number moves everything positioned requests address.
	missing, err := store.MissingItems(ctx, a.db, id)
	if err != nil {
		return err
	}
	want, err := a.replay(id, a.done)
	if err != nil {
		return err
	}
	switch {
	case missing != a.st.Missing[id]:
	case slices.Equal(live, want):
		a.st.Current[id] = meta.SnapshotID
		if !a.resumed {
			// The snapshot moved but the entries did not (a name or
			// description edit, say): the plan still fits, from here.
			a.st.Before[id] = Before{Snapshot: meta.SnapshotID, Name: meta.Name, Description: meta.Description, Items: live}
		}
		return nil
	case a.resumed && a.done < len(a.st.Requests):
		r := a.st.Requests[a.done]
		if a.id(r.Playlist) == id && r.Kind != "details" && r.Kind != "create" {
			after, err := a.replay(id, a.done+1)
			if err != nil {
				return err
			}
			if slices.Equal(live, after) {
				a.st.Current[id] = meta.SnapshotID
				a.done++
				return nil
			}
		}
	}
	if a.resumed {
		return &StateError{Code: "resume_conflict", Msg: fmt.Sprintf("%s changed since the stopped apply, so it cannot resume safely", name),
			Fix:  "spindle undo " + id + " -o undo.json",
			Note: "undo writes a plan restoring the playlist as it was before the apply; or check the plan again"}
	}
	return &StateError{Code: "playlist_changed_since_check", Msg: fmt.Sprintf("%s changed since plan check (in Spotify, or by another plan)", name),
		Fix: "spindle plan check " + store.ShellQuote(a.file), Note: "check again to see the plan against the playlist as it is now"}
}

// ownPlaylistsNamed returns the IDs of your playlists on the first page of
// Spotify's list (newest first) with this exact name.
func (a *applier) ownPlaylistsNamed(ctx context.Context, name string) ([]string, error) {
	me, err := a.db.GetState(ctx, "me.id")
	if err != nil {
		return nil, err
	}
	if me == "" {
		u, err := a.api.Me(ctx)
		if err != nil {
			return nil, err
		}
		if me = u.ID; me == "" {
			return nil, errors.New("spotify returned no user ID for /me")
		}
		if err := store.SetState(a.bg, a.db, "me.id", me); err != nil {
			return nil, err
		}
	}
	page, err := a.api.MyPlaylists(ctx, 0)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, p := range page.Items {
		if p.ID != "" && p.Owner.ID == me && store.Fold(p.Name) == store.Fold(name) {
			ids = append(ids, p.ID)
		}
	}
	return ids, nil
}

// pendingCreate settles a create the stopped apply sent without recording
// Spotify's answer. When Spotify refused it, it is sent again. When its
// outcome is unknown, the one unmanaged, empty playlist of yours with that
// name and description is adopted (checkCreates refused the apply if one
// existed when it started); with none, it is sent again only with
// resendCreate.
func (a *applier) pendingCreate(ctx context.Context) error {
	key := a.st.Pending
	if key == "" || a.st.Created[key] != "" || a.done >= len(a.st.Requests) || a.st.Requests[a.done].Playlist != key {
		a.st.Pending = ""
		return nil
	}
	if !a.st.Unsure || a.resendCreate {
		a.st.Pending = ""
		return nil
	}
	r := a.st.Requests[a.done]
	ids, err := a.ownPlaylistsNamed(ctx, *r.Name)
	if err != nil {
		return err
	}
	var fits []*spotify.Playlist
	for _, id := range ids {
		// A sync since the stop may have stored the new playlist; one that
		// is managed or spindle's already is not it.
		info, err := store.GetPlaylistInfo(ctx, a.db, id)
		var nf *store.NotFoundError
		switch {
		case err == nil:
			if info.Managed || info.CreatedBySpindle {
				continue
			}
		case !errors.As(err, &nf):
			return err
		}
		meta, err := a.api.Playlist(ctx, id)
		if err != nil {
			return err
		}
		if meta.Total() == 0 && meta.Description == *r.Description {
			fits = append(fits, meta)
		}
	}
	if len(fits) == 1 {
		if err := a.created(key, fits[0]); err != nil {
			return err
		}
		a.done++
		return nil
	}
	resend := "spindle plan apply --resend-create " + store.ShellQuote(a.file)
	if len(fits) == 0 {
		return &StateError{Code: "create_pending", Msg: fmt.Sprintf("the stopped apply may have created %q, but Spotify lists no new, empty playlist of yours by that name (it can take a moment to show)", *r.Name),
			Fix: "spindle plan apply " + store.ShellQuote(a.file), Note: "rerun in a minute; if the playlist was surely not created, " + resend + " sends the create again"}
	}
	ids = ids[:0]
	for _, f := range fits {
		ids = append(ids, f.ID)
	}
	return &StateError{Code: "conflict", Msg: fmt.Sprintf("the stopped apply may have created %q, and %d new, empty playlists of yours have that name (%s)", *r.Name, len(fits), strings.Join(ids, ", ")),
		Fix: "spindle sync --only playlists", Note: "check in Spotify which one to keep, then write a new plan"}
}

// checkCreates refuses creates still to come whose name is taken by now.
func (a *applier) checkCreates(ctx context.Context) error {
	var names []string
	for _, r := range a.st.Requests[a.done:] {
		if r.Kind == "create" {
			names = append(names, *r.Name)
		}
	}
	for _, name := range names {
		existing, err := store.PlaylistsNamed(ctx, a.db, name)
		if err != nil {
			return err
		}
		var ids []string
		for _, p := range existing {
			ids = append(ids, p.ID)
		}
		if len(ids) == 0 {
			if ids, err = a.ownPlaylistsNamed(ctx, name); err != nil {
				return err
			}
		}
		if len(ids) > 0 {
			return &StateError{Code: "create_name_taken", Msg: fmt.Sprintf("you have a playlist named %q by now (%s), so the plan would make a second one", name, strings.Join(ids, ", ")),
				Fix: "spindle plan check " + store.ShellQuote(a.file), Note: "sync and check again, or rename the playlist the plan creates"}
		}
	}
	return nil
}

// created stores a playlist the apply created (or adopted).
func (a *applier) created(key string, pl *spotify.Playlist) error {
	a.st.Created[key], a.st.Pending = pl.ID, ""
	if pl.SnapshotID != "" {
		a.st.Current[pl.ID] = pl.SnapshotID
	}
	return a.db.Tx(a.bg, func(tx *sql.Tx) error {
		if err := store.UpsertPlaylist(a.bg, tx, pl); err != nil {
			return err
		}
		if err := store.MarkCreated(a.bg, tx, pl.ID); err != nil {
			return err
		}
		if pl.SnapshotID == "" {
			return nil
		}
		return store.SaveItems(a.bg, tx, pl.ID, pl.SnapshotID, nil)
	})
}

func (a *applier) do(ctx context.Context, r Request) error {
	id := a.id(r.Playlist)
	snap := a.snapshot(id)
	var next string
	var err error
	switch r.Kind {
	case "create":
		pl, err := a.api.CreatePlaylist(ctx, *r.Name, *r.Description, r.Public)
		if err != nil {
			return err
		}
		return a.created(r.Playlist, pl)
	case "add":
		next, err = a.api.AddItems(ctx, id, r.URIs, r.Position)
	case "remove":
		next, err = a.api.RemoveItems(ctx, id, r.URIs, snap)
	case "move":
		next, err = a.api.MoveItems(ctx, id, r.Move.Start, r.Move.InsertBefore, r.Move.Length, snap)
	case "details":
		if err = a.api.ChangeDetails(ctx, id, r.Name, r.Description, nil); err == nil {
			next, err = a.currentSnapshot(ctx, id)
		}
	default:
		return fmt.Errorf("unknown request %q", r.Kind)
	}
	if next != "" {
		a.st.Current[id] = next
	}
	return err
}

// setInLibrary sends the n delete (or restore) requests from start
// together: one library request for up to spotify.MaxLibraryURIs
// playlists. A restore makes those asked public afterwards. Spotify has no
// real delete: a removed playlist still exists, keeping its visibility,
// which is what lets a restore bring it back. Every step is safe to repeat,
// so a stopped batch is resent whole.
func (a *applier) setInLibrary(ctx context.Context, start, n int) error {
	group := a.st.Requests[start : start+n]
	in := group[0].Kind == "restore"
	uris := make([]string, len(group))
	for i, r := range group {
		uris[i] = spotify.PlaylistURI(a.id(r.Playlist))
	}
	if in {
		if err := a.api.SaveToLibrary(ctx, uris); err != nil {
			return err
		}
	} else if err := a.api.RemoveFromLibrary(ctx, uris); err != nil {
		return err
	}
	for _, r := range group {
		id := a.id(r.Playlist)
		if in && r.Public {
			public := true
			if err := a.api.ChangeDetails(ctx, id, nil, nil, &public); err != nil {
				return err
			}
			// Later requests on it (a set after an undo's restore) need
			// its snapshot.
			if a.changedAfter(id, start+n) {
				next, err := a.currentSnapshot(ctx, id)
				if err != nil {
					return err
				}
				a.st.Current[id] = next
			}
		}
		if err := store.SetPlaylistRemoved(a.bg, a.db, id, !in); err != nil {
			return err
		}
	}
	return nil
}

// changedAfter reports whether a request from index i on changes the
// playlist's entries or details.
func (a *applier) changedAfter(id string, i int) bool {
	return slices.ContainsFunc(a.st.Requests[i:], func(r Request) bool { return a.id(r.Playlist) == id && !isLibrary(r) })
}

// onlyLibrary reports whether every request on the playlist key is a
// delete or restore: its entries are as the check saw them.
func (a *applier) onlyLibrary(key string) bool {
	return !slices.ContainsFunc(a.st.Requests, func(r Request) bool { return r.Playlist == key && !isLibrary(r) })
}

// currentSnapshot reads a playlist's snapshot after a details change,
// whose response carries none.
func (a *applier) currentSnapshot(ctx context.Context, id string) (string, error) {
	meta, err := a.api.Playlist(ctx, id)
	if err != nil {
		return "", err
	}
	return meta.SnapshotID, nil
}

// changesLibrary reports whether the plan deletes or restores the playlist.
// Both requests are safe to repeat, so whether the playlist is in the
// library at a resume does not decide whether the plan still fits.
func (a *applier) changesLibrary(id string) bool {
	return slices.ContainsFunc(a.st.Requests, func(r Request) bool {
		return a.id(r.Playlist) == id && (r.Kind == "delete" || r.Kind == "restore")
	})
}

// readBackDelays space out re-reads of a changed playlist while Spotify still
// serves an older snapshot than the last write returned.
var readBackDelays = []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second, 15 * time.Second, 30 * time.Second}

func readBackWait() time.Duration {
	var total time.Duration
	for _, d := range readBackDelays {
		total += d
	}
	return total
}

// readBack refreshes a changed playlist's stored copy, reading it again until
// Spotify serves the snapshot the apply's last write returned. caughtUp is
// false when it never did; meta is then the stale playlist.
func (a *applier) readBack(ctx context.Context, pid string) (*spotify.Playlist, bool, error) {
	want := a.st.Current[pid]
	return awaitRead(ctx, a.db, a.api, pid, func(s string) bool { return want != "" && s != want }, nil)
}

// awaitRead refreshes a playlist's stored copy, reading it again while stale
// says Spotify still serves an outdated snapshot. caughtUp is false when it
// never moved on; meta is then the stale playlist.
// awaitRead re-reads a playlist until stale no longer holds for its
// snapshot, waiting longer each time. first, if not nil, is a read already
// made, which counts as the first.
func awaitRead(ctx context.Context, db *store.DB, api *spotify.Client, pid string, stale func(string) bool, first *spotify.Playlist) (meta *spotify.Playlist, caughtUp bool, err error) {
	for i := 0; ; i++ {
		if i == 0 && first != nil {
			meta = first
		} else {
			meta, err = syncer.RefreshPlaylist(ctx, db, api, pid)
		}
		if err != nil || !stale(meta.SnapshotID) {
			return meta, true, err
		}
		if i == len(readBackDelays) {
			return meta, false, nil
		}
		if err := api.Pause(ctx, readBackDelays[i]); err != nil {
			return nil, false, err
		}
	}
}

// replaced maps each playlist an apply wrote to to the snapshots its
// confirmed writes left behind, and to the latest apply that wrote to it.
// Snapshot IDs only move forward, so a read showing one of them is stale.
func replaced(ctx context.Context, db *store.DB) (map[string]map[string]bool, map[string]int64, error) {
	applies, err := store.PlanApplies(ctx, db)
	if err != nil {
		return nil, nil, err
	}
	old, latest := map[string]map[string]bool{}, map[string]int64{}
	for _, l := range applies {
		st, err := loadState(&l)
		if err != nil {
			return nil, nil, err
		}
		for _, id := range Changed(st, l.Done, "ok") {
			if old[id] == nil {
				old[id], latest[id] = map[string]bool{}, l.ID
			} else if s := st.Current[id]; s != "" {
				old[id][s] = true
			}
			if s := st.Before[id].Snapshot; s != "" && !keepsSnapshot(st, id) {
				old[id][s] = true
			}
		}
	}
	return old, latest, nil
}

// keepsSnapshot reports whether every request on the playlist leaves its
// snapshot as it was: a delete, or a restore that does not make it public,
// changes only the user's library. Its snapshot from before is then still
// current, not a stale read.
func keepsSnapshot(st *State, id string) bool {
	return !slices.ContainsFunc(st.Requests, func(r Request) bool {
		pid := r.Playlist
		if c := st.Created[pid]; c != "" {
			pid = c
		}
		return pid == id && r.Kind != "delete" && (r.Kind != "restore" || r.Public)
	})
}

// ErrStaleRead means Spotify kept serving a playlist as it was before an
// apply's writes.
var ErrStaleRead = errors.New("spotify has not caught up with the last apply")

// finish reads every changed playlist back and records the apply as done.
func (a *applier) finish(ctx context.Context, hash string) (*Applied, error) {
	out := &Applied{PlanID: a.planID, Hash: hash, Resumed: a.resumed, Requests: Calls(a.st.Requests), Warnings: []string{}, Playlists: []AppliedPlaylist{}}
	var keys []string
	for _, r := range a.st.Requests {
		if !slices.Contains(keys, r.Playlist) {
			keys = append(keys, r.Playlist)
		}
	}
	changed := len(keys)
	for _, k := range slices.Sorted(maps.Keys(a.st.Expected)) {
		if !slices.Contains(keys, k) {
			keys = append(keys, k)
		}
	}
	for n, key := range keys {
		pid := a.id(key)
		ap := AppliedPlaylist{ID: pid, Name: a.st.Names[key], New: strings.HasPrefix(key, "new:"), Changed: n < changed}
		// A playlist the plan only deleted or restored kept its entries:
		// there is nothing to read back (sync stores its new snapshot).
		if !ap.Changed || a.onlyLibrary(key) {
			info, err := store.GetPlaylistInfo(ctx, a.db, pid)
			if err != nil {
				return nil, err
			}
			ap.Snapshot, ap.Tracks, ap.Removed = info.SnapshotID, info.Tracks, info.RemovedAt != ""
			out.Playlists = append(out.Playlists, ap)
			continue
		}
		meta, caughtUp, err := a.readBack(ctx, pid)
		if err != nil {
			var rl *spotify.RateLimitError
			if errors.As(err, &rl) {
				err = errors.Join(err, syncer.RecordRateLimit(a.bg, a.db, rl))
			}
			return nil, a.fail(fmt.Errorf("every change was made, but reading %s back failed (rerunning plan apply finishes this): %w", a.st.Names[key], err))
		}
		if !caughtUp {
			out.Warnings = append(out.Warnings, fmt.Sprintf("Spotify still shows %s as it was before this apply after waiting %s (its reads can lag its writes); run spindle sync later and compare with spindle show playlist %s",
				meta.Name, readBackWait(), pid))
			ap.Name, ap.Snapshot = meta.Name, meta.SnapshotID
			out.Playlists = append(out.Playlists, ap)
			continue
		}
		items, err := store.PlaylistItems(ctx, a.db, pid)
		if err != nil {
			return nil, err
		}
		got := make([]string, len(items))
		for i, it := range items {
			got[i] = it.URI
		}
		if exp := a.st.Expected[key]; !slices.Equal(got, exp) {
			what := fmt.Sprintf("%d entries, %d expected", len(got), len(exp))
			if slices.Equal(slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(exp))) {
				what = "the same entries in another order"
			}
			out.Warnings = append(out.Warnings, fmt.Sprintf("%s does not match the plan's result (%s); compare with spindle show playlist %s", meta.Name, what, pid))
		}
		ap.Name, ap.Snapshot, ap.Tracks = meta.Name, meta.SnapshotID, len(got)
		out.Playlists = append(out.Playlists, ap)
	}
	if err := a.save("ok", ""); err != nil {
		return nil, err
	}
	// The apply is done and recorded; failing to tidy old checks must not
	// report it as failed (rerunning would say it was already applied).
	if err := store.PruneChecks(a.bg, a.db); err != nil {
		out.Warnings = append(out.Warnings, "could not delete old plan checks (the next check or apply retries): "+err.Error())
	}
	return out, nil
}
