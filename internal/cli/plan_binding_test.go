package cli

import (
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/michaelyang12/spindle/internal/fakespotify"
	"github.com/michaelyang12/spindle/internal/plan"
	"github.com/michaelyang12/spindle/internal/store"
)

// ageCheck backdates a plan check past its 30 days.
func ageCheck(t *testing.T, e *cliEnv, id int64) {
	t.Helper()
	db, err := sql.Open("sqlite", e.paths.DBFile())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	old := time.Now().Add(-plan.CheckTTL - time.Hour).UTC().Format(time.RFC3339)
	if _, err := db.Exec(`UPDATE plan_log SET created_at = ? WHERE id = ?`, old, id); err != nil {
		t.Fatal(err)
	}
}

func TestPlanApplyCheckBinding(t *testing.T) {
	e := managedSunday(t)
	path := e.writePlan("a.json", map[string]any{"ops": []map[string]any{
		{"op": "add", "playlist": "Sunday Slow", "tracks": []string{uri(fakespotify.TrackFriday)}},
	}})
	other := e.writePlan("b.json", map[string]any{"ops": []map[string]any{
		{"op": "add", "playlist": "Sunday Slow", "tracks": []string{uri(fakespotify.TrackBreak)}},
	}})
	var first, second plan.CheckResult
	e.docOK("plan.check", &first, "plan", "check", path)
	e.docOK("plan.check", &second, "plan", "check", path)
	writes := e.fake.CountRequests("POST /v1/playlists/")

	r, ej := e.failJSON("plan", "apply", path, "--check-id", fmt.Sprint(first.CheckID))
	if ej.Code != "check_superseded" || r.code != exitConflict || ej.Details["latest_check_id"] != float64(second.CheckID) ||
		!strings.Contains(fixArgv(ej), fmt.Sprintf("--check-id %d", second.CheckID)) {
		t.Fatalf("superseded = %d %+v", r.code, ej)
	}
	if r, ej := e.failJSON("plan", "apply", path, "--check-id", "999"); ej.Code != "check_expired" || r.code != exitConflict || ej.Details["check_id"] != float64(999) {
		t.Fatalf("unknown check = %d %+v", r.code, ej)
	}
	r, ej = e.failJSON("plan", "apply", other, "--check-id", fmt.Sprint(second.CheckID))
	if ej.Code != "check_mismatch" || r.code != exitConflict || ej.Details["check_plan_hash"] != second.PlanHash ||
		ej.Details["file_plan_hash"] == second.PlanHash || fixArgv(ej) != "spindle plan check "+store.ShellQuote(other) {
		t.Fatalf("mismatch = %d %+v", r.code, ej)
	}
	ageCheck(t, e, second.CheckID)
	for _, args := range [][]string{{"plan", "apply", path, "--check-id", fmt.Sprint(second.CheckID)}, {"plan", "apply", path}} {
		if r, ej := e.failJSON(args...); ej.Code != "check_expired" || r.code != exitConflict {
			t.Fatalf("%v on an old check = %d %+v", args, r.code, ej)
		}
	}
	if e.fake.CountRequests("POST /v1/playlists/") != writes {
		t.Fatal("a refused apply wrote to Spotify")
	}

	// Without --check-id, apply runs the newest check and echoes it.
	var third plan.CheckResult
	e.docOK("plan.check", &third, "plan", "check", path)
	var app plan.ApplyResult
	e.docOK("plan.apply", &app, "plan", "apply", path)
	if app.Outcome != "applied" || app.CheckID == nil || *app.CheckID != third.CheckID {
		t.Fatalf("apply = %+v", app)
	}
	// The applied check replays even once it is older than 30 days: it is
	// kept with its apply.
	ageCheck(t, e, third.CheckID)
	e.ok("plan", "check", other)
	var again plan.ApplyResult
	e.docOK("plan.apply", &again, "plan", "apply", path, "--check-id", fmt.Sprint(third.CheckID))
	if again.Outcome != "already_applied" || again.ApplyID != app.ApplyID {
		t.Fatalf("replay of an old check = %+v", again)
	}
}
