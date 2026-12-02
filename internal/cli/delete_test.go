package cli

import (
	"slices"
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
		RemovedAt string `json:"removed_at"`
	}
	e.jsonOK(&info, "show", "playlist", id)
	return info.RemovedAt != ""
}

// A delete makes the playlist private and takes it out of the library; the
// row and its tracks stay, later ops on it are refused, undo restores it
// (public again, same tracks), and a sync keeps it out while deleted.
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
	}})
	probs := strings.Join(e.planErrors(bad), "\n")
	for _, want := range []string{"op 2 (add): Sunday Slow", "not in your library at this op", "op 4 (delete): a plan cannot delete a playlist it creates",
		"op 6 (restore): Sunday Slow", "is in your library at this op"} {
		if !strings.Contains(probs, want) {
			t.Fatalf("problems lack %q:\n%s", want, probs)
		}
	}

	del := e.writePlan("delete.json", map[string]any{"ops": []map[string]any{{"op": "delete", "playlist": "Sunday Slow"}}})
	var checked plan.Checked
	e.jsonOK(&checked, "plan", "check", del)
	if pc := checked.Playlists[0]; !pc.Deleted || pc.Requests != 1 || pc.After != len(start) {
		t.Fatalf("check = %+v", checked)
	}
	if text := e.ok("plan", "check", del); !strings.Contains(text, "(deleted: removed from your library, made private)") {
		t.Fatalf("check text:\n%s", text)
	}
	var app plan.Applied
	e.jsonOK(&app, "plan", "apply", del)
	if gone, public := e.fakeLibraryState(sundayID); !gone || public {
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
	e.jsonOK(&undone, "undo", sundayID, "-o", undoPath)
	ops := undone.Plan.Ops
	if u := undone.Playlists[0]; !u.Restore || u.Delete || len(ops) != 1 || ops[0].Op != "restore" || ops[0].Public == nil || !*ops[0].Public {
		t.Fatalf("undo delete = %+v", undone)
	}
	e.ok("plan", "check", undoPath)
	var restored plan.Applied
	e.jsonOK(&restored, "plan", "apply", undoPath)
	if gone, public := e.fakeLibraryState(sundayID); gone || !public {
		t.Fatalf("after undo: unfollowed %v public %v", gone, public)
	}
	if uris, _, _ := e.fakeItems(sundayID); !slices.Equal(uris, start) || e.storedRemoved(sundayID) {
		t.Fatalf("after undo: %v, stored removed %v", uris, e.storedRemoved(sundayID))
	}

	// Undoing the restore deletes it again.
	undone = undoJSON{}
	e.jsonOK(&undone, "undo", sundayID, "-o", undoPath)
	if u := undone.Playlists[0]; !u.Delete || undone.Plan.Ops[0].Op != "delete" || u.FromPlan != restored.PlanID {
		t.Fatalf("undo restore = %+v", undone)
	}
}

// A delete that stops after making the playlist private resumes: the
// snapshot moved but the tracks did not, and a 5xx may have gone through,
// so the delete is sent again (it is safe to repeat).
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
	if gone, public := e.fakeLibraryState(sundayID); gone || public {
		t.Fatalf("after the stop: unfollowed %v public %v", gone, public)
	}
	var app plan.Applied
	e.jsonOK(&app, "plan", "apply", del)
	if gone, _ := e.fakeLibraryState(sundayID); !gone || !app.Resumed || !e.storedRemoved(sundayID) {
		t.Fatalf("resume: unfollowed %v, %+v", gone, app)
	}
}
