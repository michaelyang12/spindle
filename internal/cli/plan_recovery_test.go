package cli

import (
	"bytes"
	"context"
	"github.com/michaelyang12/spindle/internal/contract"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/michaelyang12/spindle/internal/fakespotify"
	"github.com/michaelyang12/spindle/internal/plan"
)

func TestPlanApplyWaitsForStaleRead(t *testing.T) {
	for _, tc := range []struct {
		name     string
		stale    int
		waits    int
		caughtUp bool
	}{
		{"catches up", 2, 2, true},
		{"never catches up", 100, 5, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newCLI(t)
			e.login()
			e.seedLibrary()
			e.ok("sync")
			e.ok("playlist", "manage", "Sunday Slow")
			path := e.writePlan("plan.json", map[string]any{"description": "one more", "ops": []map[string]any{
				{"op": "add", "playlist": sundayID, "tracks": []string{uri(fakespotify.TrackFriday)}},
			}})
			e.ok("plan", "check", path)
			e.fake.Lock()
			e.fake.StaleReads = tc.stale
			e.fake.Unlock()
			e.sleeps = nil

			var app plan.ApplyResult
			e.docOK("plan.apply", &app, "plan", "apply", path)
			if len(e.sleeps) != tc.waits || len(app.Waits) != tc.waits {
				t.Fatalf("waited %v, reported %+v", e.sleeps, app.Waits)
			}
			for _, w := range app.Waits {
				if w.Cause != "readback" || *w.PlaylistKey != sundayID || *w.Bucket != "playlists" || w.HTTPStatus != nil {
					t.Fatalf("wait = %+v", w)
				}
			}
			if tc.caughtUp {
				if len(app.Warnings) != 0 || *app.Playlists[0].TrackCount != 4 {
					t.Fatalf("apply = %+v", app)
				}
				return
			}
			if len(app.Warnings) != 1 || !strings.Contains(app.Warnings[0].Message, "still shows Sunday Slow as it was before this apply after waiting 59s") {
				t.Fatalf("apply = %+v", app)
			}
		})
	}
}

func TestPlanCheckWaitsForStaleRead(t *testing.T) {
	setup := func(t *testing.T, stale int) (*cliEnv, string) {
		e := newCLI(t)
		e.login()
		e.seedLibrary()
		e.ok("sync")
		e.ok("playlist", "manage", "Sunday Slow")
		first := e.writePlan("first.json", map[string]any{"description": "first", "ops": []map[string]any{
			{"op": "add", "playlist": sundayID, "tracks": []string{uri(fakespotify.TrackFriday)}},
		}})
		e.ok("plan", "check", first)
		e.fake.Lock()
		e.fake.StaleReads = stale
		e.fake.Unlock()
		e.ok("plan", "apply", first)
		e.sleeps = nil
		return e, e.writePlan("second.json", map[string]any{"description": "second", "ops": []map[string]any{
			{"op": "add", "playlist": sundayID, "tracks": []string{uri(fakespotify.TrackComing)}},
		}})
	}

	t.Run("catches up", func(t *testing.T) {
		// The apply's six reads are all stale; the check's third is not.
		e, second := setup(t, 8)
		var chk plan.CheckResult
		e.docOK("plan.check", &chk, "plan", "check", second)
		if len(e.sleeps) != 2 || *chk.Playlists[0].BeforeTrackCount != 4 || chk.Playlists[0].AfterTrackCount != 5 {
			t.Fatalf("waited %v, check = %+v", e.sleeps, chk.Playlists)
		}
	})

	t.Run("never catches up", func(t *testing.T) {
		e, second := setup(t, 100)
		r := e.fail("plan", "check", second)
		if r.code != exitRateLimit || len(e.sleeps) != 5 || !strings.Contains(r.stderr, "still shows Sunday Slow as it was before plan apply") {
			t.Fatalf("code %d, waited %v: %s", r.code, e.sleeps, r.stderr)
		}
	})

	t.Run("changed elsewhere", func(t *testing.T) {
		e, second := setup(t, 0)
		e.fake.Lock()
		p := e.fake.Playlist(sundayID)
		p.Items = p.Items[1:]
		p.Snapshot = e.fake.NewSnapshot()
		e.fake.Unlock()
		var chk plan.CheckResult
		e.docOK("plan.check", &chk, "plan", "check", second)
		if len(e.sleeps) != 0 || *chk.Playlists[0].BeforeTrackCount != 3 {
			t.Fatalf("waited %v, check = %+v", e.sleeps, chk.Playlists)
		}
	})
}

// Undoing an older apply restores the playlist to before it, so later
// applies' changes to it go too; the undo lists them.
func TestUndoPlanListsLaterApplies(t *testing.T) {
	e := managedSunday(t)
	start, _, _ := e.fakeItems(sundayID)
	apply := func(name, track string) int64 {
		path := e.writePlan(name, map[string]any{"ops": []map[string]any{
			{"op": "add", "playlist": sundayID, "tracks": []string{uri(track)}},
		}})
		e.ok("plan", "check", path)
		var app plan.ApplyResult
		e.docOK("plan.apply", &app, "plan", "apply", path)
		return app.ApplyID
	}
	first := apply("first.json", fakespotify.TrackFriday)
	second := apply("second.json", fakespotify.TrackBreak)

	out := filepath.Join(t.TempDir(), "undo-first.json")
	var undone undoJSON
	e.docOK("undo", &undone, "undo", "--apply", strconv.FormatInt(first, 10), "-o", out)
	u := undone.Playlists[0]
	if u.ApplyID != first || !slices.Equal(u.LaterApplies, []int64{second}) || u.RemoveCount != 2 ||
		!slices.Equal(undone.Plan.Ops[0].Tracks, start) {
		t.Fatalf("undo --apply %d = %+v, ops %+v", first, u, undone.Plan.Ops)
	}
	// The written plan links back to the apply it undoes, and checks with
	// the hash undo reported.
	if ud := undone.Plan.Undoes; ud == nil || ud.ApplyID != first || !slices.Equal(ud.Playlists, []string{sundayID}) ||
		!slices.Equal(ud.LaterApplies, []int64{second}) || undone.ApplyID != first || !slices.Equal(undone.LaterApplies, []int64{second}) ||
		!filepath.IsAbs(undone.Path) || undone.Plan.VersionMissing {
		t.Fatalf("undo = %+v, undoes %+v", undone, undone.Plan.Undoes)
	}
	var chk plan.CheckResult
	e.docOK("plan.check", &chk, "plan", "check", out)
	if chk.PlanHash != undone.PlanHash || chk.Undoes == nil || chk.Undoes.ApplyID != first || len(chk.Warnings) != 0 {
		t.Fatalf("check of the undo plan: hash %s (undo said %s), undoes %+v, warnings %+v", chk.PlanHash, undone.PlanHash, chk.Undoes, chk.Warnings)
	}
	if text := e.ok("undo", "--apply", strconv.FormatInt(first, 10), "-o", out, "--overwrite"); !strings.Contains(text, "also undoes what later applies changed: "+strconv.FormatInt(second, 10)) {
		t.Fatalf("undo output does not list the later apply:\n%s", text)
	}

	// Undoing the playlist picks its latest apply, which nothing came after.
	e.docOK("undo", &undone, "undo", sundayID, "-o", out, "--overwrite")
	if u := undone.Playlists[0]; u.ApplyID != second || len(u.LaterApplies) != 0 || u.RemoveCount != 1 {
		t.Fatalf("undo %s = %+v", sundayID, u)
	}
}

type crashAfter struct{ method, path string }

func (c crashAfter) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := http.DefaultTransport.RoundTrip(req)
	if req.Method == c.method && req.URL.Path == c.path {
		panic("simulated crash")
	}
	return resp, err
}

func TestPlanApplyResumesAfterCrashDuringCreate(t *testing.T) {
	e := managedSunday(t)
	path := e.writePlan("create.json", map[string]any{"ops": []map[string]any{
		{"op": "create", "name": "Focus", "tracks": []string{uri(fakespotify.TrackMaria)}},
	}})
	e.ok("plan", "check", path)
	func() {
		defer func() { recover() }()
		var out, errb bytes.Buffer
		a := e.app(&out, &errb)
		a.httpClient = &http.Client{Transport: crashAfter{"POST", "/v1/me/playlists"}}
		a.run(context.Background(), []string{"plan", "apply", path})
		t.Fatal("the apply did not crash")
	}()
	// Recorded as running with no process holding the lock: interrupted,
	// and the create may have reached Spotify.
	var log contract.List[plan.LogEntry]
	e.docOK("plan.log", &log, "plan", "log", "--applies")
	if it := log.Items[0]; it.Status != "interrupted" || !it.Resumable || !it.Unsure || it.Error != nil || it.Resume == nil {
		t.Fatalf("crashed apply in plan log = %+v", it)
	}
	var app plan.ApplyResult
	e.docOK("plan.apply", &app, "plan", "apply", path)
	n := 0
	e.fake.Lock()
	for _, p := range e.fake.Playlists {
		if p.Name == "Focus" {
			n++
		}
	}
	e.fake.Unlock()
	if uris, _, _ := e.fakeItems(*app.Playlists[0].ID); n != 1 || app.Outcome != "resumed" || !slices.Equal(uris, []string{uri(fakespotify.TrackMaria)}) {
		t.Fatalf("after a crash during create: %d Focus, %+v, %v", n, app, uris)
	}
}
