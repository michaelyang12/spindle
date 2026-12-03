package cli

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/michaelyang12/spindle/internal/fakespotify"
	"github.com/michaelyang12/spindle/internal/plan"
)

func (e *cliEnv) fakeLibraryState(id string) (unfollowed, public bool) {
	e.fake.Lock()
	defer e.fake.Unlock()
	p := e.fake.Playlist(id)
	return p.Unfollowed, p.Public
}

func (e *cliEnv) storedRemoved(id string) bool {
	e.t.Helper()
	var info struct {
		RemovedAt *string `json:"removed_at"`
	}
	e.docOK("show.playlist", &info, "show", "playlist", id)
	return info.RemovedAt != nil
}

// A delete takes the playlist out of the library and leaves it public; the
// row and its tracks stay, later ops on it are refused, undo restores it
// (same tracks, still public), and a sync keeps it out while deleted.
func TestPlanDeleteRestoreUndo(t *testing.T) {
	e := managedSunday(t)
	e.fake.Lock()
	e.fake.Playlist(sundayID).Public = true
	e.fake.Unlock()
	start, _, _ := e.fakeItems(sundayID)

	bad := e.writePlan("bad.json", map[string]any{"ops": []map[string]any{
		{"op": "delete", "playlist": "Sunday Slow"},
		{"op": "add", "playlist": sundayID, "tracks": []string{uri(fakespotify.TrackFriday)}},
		{"op": "create", "name": "Fresh"},
		{"op": "delete", "playlist": "Fresh"},
		{"op": "restore", "playlist": sundayID, "public": true},
		{"op": "restore", "playlist": sundayID},
		{"op": "delete", "playlists": []string{sundayID, "Sunday Slow"}},
	}})
	probs := strings.Join(e.planErrors(bad), "\n")
	for _, want := range []string{"/ops/1/playlist: Sunday Slow", "not in your library at this op", "/ops/3/playlist: a plan cannot delete a playlist it creates",
		"/ops/5/playlist: Sunday Slow", "is in your library at this op", "/ops/6/playlists/1: \"Sunday Slow\" is the same playlist as one listed before it"} {
		if !strings.Contains(probs, want) {
			t.Fatalf("problems lack %q:\n%s", want, probs)
		}
	}

	del := e.writePlan("delete.json", map[string]any{"ops": []map[string]any{{"op": "delete", "playlist": "Sunday Slow"}}})
	var checked plan.CheckResult
	e.docOK("plan.check", &checked, "plan", "check", del)
	// The delete counts in the shared requests, not the playlist's own.
	if pc := checked.Playlists[0]; !pc.Deleted || pc.Progress.SpotifyRequests.Total != 0 || pc.Progress.Steps.Total != 1 ||
		checked.Progress.SpotifyRequests.Total != 1 || checked.SharedSpotifyRequests.Total != 1 || pc.AfterTrackCount != len(start) {
		t.Fatalf("check = %+v", checked)
	}
	if text := e.ok("plan", "check", del); !strings.Contains(text, "(deleted: removed from your library)") {
		t.Fatalf("check text:\n%s", text)
	}
	var app plan.ApplyResult
	e.docOK("plan.apply", &app, "plan", "apply", del)
	if gone, public := e.fakeLibraryState(sundayID); !gone || !public {
		t.Fatalf("after delete: unfollowed %v public %v", gone, public)
	}
	if !e.storedRemoved(sundayID) {
		t.Fatal("delete did not mark the playlist removed")
	}
	e.ok("sync")
	if !e.storedRemoved(sundayID) {
		t.Fatal("sync brought the deleted playlist back")
	}

	// Ops on a deleted playlist are refused, by name and by ID.
	more := e.writePlan("more.json", map[string]any{"ops": []map[string]any{{"op": "rename", "playlist": sundayID, "name": "x"}}})
	if probs := strings.Join(e.planErrors(more), "\n"); !strings.Contains(probs, "restore op before this one") {
		t.Fatalf("rename of deleted playlist: %s", probs)
	}

	undoPath := t.TempDir() + "/undo.json"
	var undone undoJSON
	e.docOK("undo", &undone, "undo", sundayID, "-o", undoPath)
	ops := undone.Plan.Ops
	if u := undone.Playlists[0]; !u.Restore || u.Delete || len(ops) != 1 || ops[0].Op != "restore" || ops[0].Public != nil {
		t.Fatalf("undo delete = %+v", undone)
	}
	e.ok("plan", "check", undoPath)
	var restored plan.ApplyResult
	e.docOK("plan.apply", &restored, "plan", "apply", undoPath)
	if gone, public := e.fakeLibraryState(sundayID); gone || !public {
		t.Fatalf("after undo: unfollowed %v public %v", gone, public)
	}
	if uris, _, _ := e.fakeItems(sundayID); !slices.Equal(uris, start) || e.storedRemoved(sundayID) {
		t.Fatalf("after undo: %v, stored removed %v", uris, e.storedRemoved(sundayID))
	}

	// Undoing the restore deletes it again.
	undone = undoJSON{}
	e.docOK("undo", &undone, "undo", sundayID, "-o", undoPath, "--overwrite")
	if u := undone.Playlists[0]; !u.Delete || undone.Plan.Ops[0].Op != "delete" || u.ApplyID != restored.ApplyID {
		t.Fatalf("undo restore = %+v", undone)
	}
}

// A delete that stops on a 5xx resumes: the 5xx may have gone through, so
// the delete is sent again (it is safe to repeat).
func TestPlanDeleteResumes(t *testing.T) {
	e := managedSunday(t)
	e.fake.Lock()
	e.fake.Playlist(sundayID).Public = true
	e.fake.Unlock()
	e.ok("sync")
	del := e.writePlan("delete.json", map[string]any{"ops": []map[string]any{{"op": "delete", "playlist": sundayID}}})
	e.ok("plan", "check", del)
	e.fake.Queue("DELETE", "/v1/me/library", fakespotify.Response{Status: 502, Body: `{"error":{"status":502,"message":"Bad gateway"}}`})
	e.fail("plan", "apply", del)
	if gone, public := e.fakeLibraryState(sundayID); gone || !public {
		t.Fatalf("after the stop: unfollowed %v public %v", gone, public)
	}
	var app plan.ApplyResult
	e.docOK("plan.apply", &app, "plan", "apply", del)
	if gone, _ := e.fakeLibraryState(sundayID); !gone || app.Outcome != "resumed" || !e.storedRemoved(sundayID) {
		t.Fatalf("resume: unfollowed %v, %+v", gone, app)
	}
}

// Deleting many playlists in one op costs a few requests, none per
// playlist: check and apply read metadata from the playlist list (50 a
// request), library removals go 40 a request, visibility is left alone, and
// deleted playlists are not read back. Undo restores them the same way.
func TestPlanDeleteManyIsBatched(t *testing.T) {
	e := newCLI(t)
	e.login()
	e.seedLibrary()
	e.fake.Lock()
	var ids []string
	for i := range 45 {
		id := fmt.Sprintf("Bulk%018d", i)
		ids = append(ids, id)
		e.fake.Playlists = append(e.fake.Playlists, &fakespotify.Playlist{ID: id, Name: fmt.Sprintf("bulk %d", i), OwnerID: fakespotify.MeID, Public: true,
			Snapshot: "s" + id, Items: []fakespotify.Item{{URI: uri(fakespotify.TrackMaria), AddedAt: "2026-10-01T00:00:00Z", AddedBy: fakespotify.MeID}}})
	}
	e.fake.Unlock()
	e.ok("sync")
	e.ok(append([]string{"playlist", "manage"}, ids...)...)
	del := e.writePlan("delete.json", map[string]any{"ops": []map[string]any{{"op": "delete", "playlists": ids}}})

	before := len(e.fake.RequestLog())
	// check counts the requests apply sends, not one per playlist.
	text := e.ok("plan", "check", del)
	if !strings.Contains(text, "2 Spotify requests.") || strings.Contains(text, "1 request") || strings.Contains(text, "warning") {
		t.Fatalf("check output:\n%s", text)
	}
	var app plan.ApplyResult
	e.docOK("plan.apply", &app, "plan", "apply", del)
	if app.Progress.SpotifyRequests.Total != 2 {
		t.Fatalf("apply requests = %d, want 2", app.Progress.SpotifyRequests.Total)
	}
	reqs := e.fake.RequestLog()[before:]
	count := func(prefix string) int {
		n := 0
		for _, r := range reqs {
			if strings.HasPrefix(r, prefix) {
				n++
			}
		}
		return n
	}
	if got := count("GET /v1/playlists/"); got != 0 {
		t.Fatalf("%d single-playlist reads:\n%s", got, strings.Join(reqs, "\n"))
	}
	if count("DELETE /v1/me/library") != 2 || count("PUT /v1/playlists/") != 0 || count("GET /v1/me/playlists") > 4 {
		t.Fatalf("requests:\n%s", strings.Join(reqs, "\n"))
	}
	t.Logf("check + apply of 45 deletes: %d requests", len(reqs))
	if len(reqs) > 2+4 {
		t.Fatalf("%d requests for 45 deletes", len(reqs))
	}
	for _, p := range app.Playlists {
		if !p.Deleted {
			t.Fatalf("apply result = %+v", app.Playlists)
		}
	}
	for _, id := range []string{ids[0], ids[44]} {
		if gone, public := e.fakeLibraryState(id); !gone || !public || !e.storedRemoved(id) {
			t.Fatalf("%s after delete: unfollowed %v public %v", id, gone, public)
		}
	}

	undoPath := t.TempDir() + "/undo.json"
	before = len(e.fake.RequestLog())
	var undone undoJSON
	e.docOK("undo", &undone, "undo", "--apply", strconv.FormatInt(app.ApplyID, 10), "-o", undoPath)
	if len(undone.Plan.Ops) != 45 {
		t.Fatalf("undo ops = %+v", undone.Plan.Ops)
	}
	if text := e.ok("plan", "check", undoPath); !strings.Contains(text, "2 Spotify requests.") {
		t.Fatalf("undo check output:\n%s", text)
	}
	e.ok("plan", "apply", undoPath)
	reqs = e.fake.RequestLog()[before:]
	t.Logf("undo + check + apply of 45 restores: %d requests", len(reqs))
	if count("PUT /v1/me/library") != 2 || count("PUT /v1/playlists/") != 0 {
		t.Fatalf("undo requests:\n%s", strings.Join(reqs, "\n"))
	}
	for _, id := range []string{ids[0], ids[44]} {
		if gone, public := e.fakeLibraryState(id); gone || !public || e.storedRemoved(id) {
			t.Fatalf("%s after undo: unfollowed %v public %v", id, gone, public)
		}
	}
}

// plan check looks up tracks not stored locally in the catalog bucket: a
// catalog quota holds the check back (exit 75) until --force, and does not
// stop checks that need no lookup.
func TestPlanCheckRespectsCatalogBackoff(t *testing.T) {
	e := managedSunday(t)
	fresh := e.fake.AddSynthTracks(1)[0]
	e.fake.Queue("GET", "/v1/tracks/"+fresh, fakespotify.Response{Status: 429, Body: string(fakespotify.Fixture("error_429_quota.json")), Header: map[string]string{"Retry-After": "7200"}})
	add := e.writePlan("add.json", map[string]any{"ops": []map[string]any{{"op": "add", "playlist": sundayID, "tracks": []string{uri(fresh)}}}})
	if r := e.fail("plan", "check", add); r.code != exitRateLimit || !strings.Contains(r.stderr, "quota exceeded (catalog)") {
		t.Fatalf("first check: %d %s", r.code, r.stderr)
	}
	before := e.fake.CountRequests("GET /v1/tracks/")
	if r := e.fail("plan", "check", add); r.code != exitRateLimit || !strings.Contains(r.stderr, "need a Spotify lookup") || e.fake.CountRequests("GET /v1/tracks/") != before {
		t.Fatalf("check during the back-off: %d %s", r.code, r.stderr)
	}
	stored := e.writePlan("stored.json", map[string]any{"ops": []map[string]any{{"op": "rename", "playlist": sundayID, "name": "Sunday Slower"}}})
	e.ok("plan", "check", stored)
	e.ok("plan", "check", add, "--force")
}

// A delete op names one playlist or a list, not both and not an empty list.
func TestPlanDeleteShape(t *testing.T) {
	e := managedSunday(t)
	bad := e.writePlan("bad.json", map[string]any{"ops": []map[string]any{
		{"op": "delete", "playlist": sundayID, "playlists": []string{sundayID}},
		{"op": "delete", "playlists": []string{}},
	}})
	probs := strings.Join(e.planErrors(bad), "\n")
	for _, want := range []string{`/ops/0: delete takes "playlist" (one) or "playlists" (a list), not both`, "/ops/1/playlists: playlists is empty"} {
		if !strings.Contains(probs, want) {
			t.Fatalf("problems lack %q:\n%s", want, probs)
		}
	}
}

// A restore leaves a private playlist private unless it asks for public.
func TestPlanRestorePublic(t *testing.T) {
	e := managedSunday(t)
	e.fake.Lock()
	e.fake.Playlist(sundayID).Public = false
	e.fake.Unlock()
	e.ok("sync")
	del := e.writePlan("delete.json", map[string]any{"ops": []map[string]any{{"op": "delete", "playlists": []string{sundayID}}}})
	e.ok("plan", "check", del)
	e.ok("plan", "apply", del)
	res := e.writePlan("restore.json", map[string]any{"ops": []map[string]any{{"op": "restore", "playlist": sundayID, "public": true}}})
	if text := e.ok("plan", "check", res); !strings.Contains(text, "(restored to your library, public)") {
		t.Fatalf("check text:\n%s", text)
	}
	e.ok("plan", "apply", res)
	if gone, public := e.fakeLibraryState(sundayID); gone || !public {
		t.Fatalf("after restore: unfollowed %v public %v", gone, public)
	}
}
