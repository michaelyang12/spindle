package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/michaelyang12/spindle/internal/fakespotify"
	"github.com/michaelyang12/spindle/internal/plan"
	"github.com/michaelyang12/spindle/internal/spotify"
	"github.com/michaelyang12/spindle/internal/store"
)

const sundayID = "6aWdjOr3Bf3yLeNhHnXmV1"

// writePlan writes v as a plan file, indented so problems fall on distinct
// lines; a map without "version" gets version 1.
func (e *cliEnv) writePlan(name string, v any) string {
	e.t.Helper()
	if m, ok := v.(map[string]any); ok {
		if _, has := m["version"]; !has {
			m = maps.Clone(m)
			m["version"] = 1
			v = m
		}
	}
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		e.t.Fatal(err)
	}
	path := filepath.Join(e.t.TempDir(), name)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		e.t.Fatal(err)
	}
	return path
}

// fakeItems returns a fake playlist's URIs and added_at by URI.
func (e *cliEnv) fakeItems(id string) ([]string, map[string]string, string) {
	e.fake.Lock()
	defer e.fake.Unlock()
	p := e.fake.Playlist(id)
	if p == nil {
		e.t.Fatalf("no fake playlist %s", id)
	}
	var uris []string
	added := map[string]string{}
	for _, it := range p.Items {
		uris = append(uris, it.URI)
		added[it.URI] = it.AddedAt
	}
	return uris, added, p.Name
}

func uri(id string) string { return spotify.TrackURI(id) }

func TestPlanCheckApplyUndo(t *testing.T) {
	e := newCLI(t)
	e.login()
	e.seedLibrary()
	e.ok("sync")

	var pls store.List[store.PlaylistInfo]
	e.jsonOK(&pls, "playlist", "ls")
	if pls.Total != 1 || pls.Items[0].Name != "Sunday Slow" || pls.Items[0].Managed || pls.Items[0].Tracks != 3 {
		t.Fatalf("playlist ls = %+v", pls)
	}

	full := map[string]any{"description": "sunday reset", "ops": []map[string]any{
		{"op": "create", "name": "Late Night Soul", "description": "slow and warm"},
		{"op": "add", "playlist": "Late Night Soul", "tracks": []string{uri(fakespotify.TrackMaria), "https://open.spotify.com/track/" + fakespotify.TrackComing + "?si=x"}},
		{"op": "add", "playlist": "Sunday Slow", "tracks": []string{uri(fakespotify.TrackFriday)}, "position": 0},
		{"op": "remove", "playlist": sundayID, "tracks": []string{uri(fakespotify.TrackKerala)}},
		{"op": "reorder", "playlist": "Sunday Slow", "tracks": []string{uri(fakespotify.TrackMaria), fakespotify.EpisodeURI, uri(fakespotify.TrackFriday)}},
		{"op": "rename", "playlist": "Sunday Slow", "name": "Sunday Morning"},
	}}
	path := e.writePlan("plan.json", full)

	// Unmanaged playlists are refused, with the command that opts them in.
	r, ej := e.failJSON("plan", "check", path)
	if r.code != exitConflict || len(ej.Problems) != 4 || ej.Problems[0].Code != "not_managed" || *ej.Problems[0].Location.Pointer != "/ops/2/playlist" || *ej.Problems[0].Location.Line != 19 || *ej.Problems[0].Phase != "resolve" ||
		*ej.Problems[0].Location.Path != path || actionText(ej.Problems[0].Actions[0]) != "spindle playlist manage "+sundayID {
		t.Fatalf("unmanaged: %s", r.stderr)
	}
	out := e.ok("playlist", "manage", "Sunday Slow")
	if !strings.Contains(out, "is now managed") {
		t.Fatalf("manage: %s", out)
	}
	if r := e.fail("plan", "apply", path); !strings.Contains(r.stderr, "has not been checked") || !strings.Contains(r.stderr, "fix: spindle plan check") {
		t.Fatalf("apply before check: %s", r.stderr)
	}
	before := e.fake.CountRequests("POST ")
	lookups := e.fake.CountRequests("GET /v1/tracks/" + fakespotify.TrackComing)

	var chk plan.CheckResult
	e.docOK("plan.check", &chk, "plan", "check", path)
	if chk.Progress.SpotifyRequests.Total != 6 || len(chk.Playlists) != 2 || e.fake.CountRequests("POST ") != before {
		t.Fatalf("check = %+v", chk)
	}
	newPl, sunday := chk.Playlists[0], chk.Playlists[1]
	if !newPl.Created || newPl.Key != "/ops/0" || newPl.ID != nil || newPl.AfterTrackCount != 2 || *newPl.Added[1].Name != "Coming Home" ||
		newPl.Added[1].Track == nil || newPl.Added[1].Track.Artists[0].Name == "" || *newPl.Added[1].Source != "/ops/1/tracks/1" ||
		newPl.Changes.Public == nil || newPl.Changes.Public.To || newPl.Changes.Public.From != nil ||
		*sunday.ID != sundayID || sunday.Key != sundayID || sunday.Name != "Sunday Morning" || sunday.Changes.Name == nil || *sunday.Changes.Name.From != "Sunday Slow" ||
		*sunday.BeforeTrackCount != 3 || sunday.AfterTrackCount != 3 || len(sunday.Result) != 3 ||
		len(sunday.Added) != 1 || sunday.Added[0].Position != 2 || len(sunday.Removed) != 1 || *sunday.Removed[0].Name != "Kerala" ||
		sunday.Removed[0].Source == nil || sunday.MoveCount != 1 {
		data, _ := json.MarshalIndent(chk.Playlists, "", " ")
		t.Fatalf("check playlists = %s", data)
	}
	if chk.Requests.Sent == 0 || chk.Requests.ByBucket["playlists"] == 0 || chk.CheckID == 0 || chk.Source.Kind != "file" || !filepath.IsAbs(*chk.Source.Path) {
		t.Fatalf("check requests %+v, id %d, source %+v", chk.Requests, chk.CheckID, chk.Source)
	}
	if e.fake.CountRequests("GET /v1/tracks/"+fakespotify.TrackComing) != lookups+1 {
		t.Fatal("a track not stored locally was not looked up")
	}
	out = e.ok("plan", "check", path)
	for _, want := range []string{"Late Night Soul  (new, private)", "+   2  Leon Bridges - Coming Home", `renamed from "Sunday Slow"`,
		"3 -> 3 tracks: 1 added, 1 removed, reordered with 1 move; 4 requests", "-   2  Bonobo - Kerala", "6 Spotify requests. Once the user agrees, apply with: spindle plan apply"} {
		if !strings.Contains(out, want) {
			t.Fatalf("check table lacks %q:\n%s", want, out)
		}
	}

	var app plan.Applied
	e.jsonOK(&app, "plan", "apply", path)
	if app.Requests != 6 || len(app.Playlists) != 2 || len(app.Warnings) != 0 {
		t.Fatalf("apply = %+v", app)
	}
	uris, added, name := e.fakeItems(sundayID)
	if name != "Sunday Morning" || !slices.Equal(uris, []string{uri(fakespotify.TrackMaria), fakespotify.EpisodeURI, uri(fakespotify.TrackFriday)}) ||
		added[uri(fakespotify.TrackMaria)] != "2026-10-01T00:00:00Z" {
		t.Fatalf("sunday after apply = %s %v %v", name, uris, added)
	}
	var newID string
	for _, p := range app.Playlists {
		if p.New {
			newID = p.ID
		}
	}
	if uris, _, _ := e.fakeItems(newID); !slices.Equal(uris, []string{uri(fakespotify.TrackMaria), uri(fakespotify.TrackComing)}) {
		t.Fatalf("new playlist = %v", uris)
	}
	e.jsonOK(&pls, "playlist", "ls", "--managed")
	if pls.Total != 2 || !pls.Items[0].CreatedBySpindle && !pls.Items[1].CreatedBySpindle {
		t.Fatalf("managed after apply = %+v", pls)
	}
	if r := e.fail("plan", "apply", path); !strings.Contains(r.stderr, "already applied") {
		t.Fatalf("second apply: %s", r.stderr)
	}
	// The apply keeps Sunday's entries from before it, for undo, and the
	// check it ran is deleted.
	var row struct {
		Items []struct {
			Before string  `json:"before"`
			Checks float64 `json:"checks"`
		} `json:"items"`
	}
	e.jsonOK(&row, "sql", fmt.Sprintf(`SELECT json_extract(state, '$.before.%s.items') AS before,
		(SELECT count(*) FROM plan_log c WHERE c.action = 'check' AND c.plan_hash = plan_log.plan_hash) AS checks
		FROM plan_log WHERE id = %d`, sundayID, app.PlanID))
	if len(row.Items) != 1 || row.Items[0].Checks != 0 || !strings.Contains(row.Items[0].Before, uri(fakespotify.TrackKerala)) {
		t.Fatalf("apply row = %+v", row.Items)
	}

	// Undo writes a plan that restores the playlist; applying it does.
	undoPath := filepath.Join(t.TempDir(), "undo.json")
	var undone undoJSON
	e.jsonOK(&undone, "undo", "Sunday Morning", "-o", undoPath)
	un := undone.Playlists[0]
	if len(undone.Playlists) != 1 || un.ToSnapshot != "snapA" || un.FromPlan != app.PlanID || un.Removes != 1 || un.Adds != 1 || !un.Reorder || !un.Rename ||
		undone.Plan.Ops[0].Op != "set" || undone.Path != undoPath {
		t.Fatalf("undo = %+v", undone)
	}
	e.ok("plan", "check", undoPath)
	e.ok("plan", "apply", undoPath)
	uris, added, name = e.fakeItems(sundayID)
	if name != "Sunday Slow" || !slices.Equal(uris, []string{uri(fakespotify.TrackMaria), uri(fakespotify.TrackKerala), fakespotify.EpisodeURI}) ||
		added[uri(fakespotify.TrackMaria)] != "2026-10-01T00:00:00Z" {
		t.Fatalf("sunday after undo = %s %v %v", name, uris, added)
	}
	// Undoing a create deletes the playlist.
	undone = undoJSON{}
	e.jsonOK(&undone, "undo", newID, "-o", undoPath)
	if un := undone.Playlists[0]; un.ToSnapshot != "" || !un.Delete || len(undone.Plan.Ops) != 1 || undone.Plan.Ops[0].Op != "delete" {
		t.Fatalf("undo created = %+v", undone)
	}
	for _, args := range [][]string{{"undo", sundayID}, {"undo", sundayID, "-o", "-"}, {"undo", sundayID, "--plan", "1", "-o", "u.json"}, {"undo", "-o", "u.json"}} {
		if r := e.fail(args...); r.code != exitUsage {
			t.Fatalf("%v: %d %s", args, r.code, r.stderr)
		}
	}
}

// TestUndoNamesItsTwoForms: undo needs exactly one of a playlist and
// --plan, and says which forms it takes; --plan 0 is an ID, not absent.
func TestUndoNamesItsTwoForms(t *testing.T) {
	e := newCLI(t)
	e.login()
	e.seedLibrary()
	e.ok("sync")
	out := filepath.Join(t.TempDir(), "u.json")
	forms := "spindle undo <playlist> -o <plan.json>, or spindle undo --plan <apply id> -o <plan.json>"
	cases := []struct {
		args []string
		want string
	}{
		{[]string{"undo", "-o", out}, "name what to undo: " + forms},
		{[]string{"undo", sundayID, "--plan", "1", "-o", out}, "give a playlist or --plan <apply id>, not both: " + forms},
		{[]string{"undo", sundayID, "--plan", "0", "-o", out}, "not both"},
	}
	for _, c := range cases {
		r, ej := e.failJSON(c.args...)
		if ej.Code != "usage" || r.code != exitUsage || !strings.Contains(ej.Message, c.want) || fixArgv(ej) != "spindle undo --help" {
			t.Errorf("%v: exit %d %s", c.args, r.code, r.stderr)
		}
	}
	if r := e.fail("undo", "--plan", "0", "-o", out); r.code == exitUsage || !strings.Contains(r.stderr, "there is no plan 0") {
		t.Errorf("undo --plan 0: exit %d %s", r.code, r.stderr)
	}
}

type undoJSON struct {
	Path      string          `json:"path"`
	Plan      plan.Plan       `json:"plan"`
	Playlists []plan.UndoInfo `json:"playlists"`
}

func TestPlanApplyGuardsAndResume(t *testing.T) {
	e := newCLI(t)
	e.login()
	e.seedLibrary()
	e.ok("sync")
	e.ok("playlist", "manage", sundayID)

	// A playlist changed in Spotify after the check is not applied to.
	path := e.writePlan("a.json", map[string]any{"ops": []map[string]any{
		{"op": "add", "playlist": "Sunday Slow", "tracks": []string{uri(fakespotify.TrackFriday)}},
	}})
	e.ok("plan", "check", path)
	e.fake.Lock()
	p := e.fake.Playlist(sundayID)
	p.Items = append(p.Items, fakespotify.Item{URI: uri(fakespotify.TrackBreak), AddedAt: "2026-11-30T00:00:00Z", AddedBy: fakespotify.MeID})
	p.Snapshot = e.fake.NewSnapshot()
	e.fake.Unlock()
	writes := e.fake.CountRequests("POST /v1/playlists/")
	if r := e.fail("plan", "apply", path); !strings.Contains(r.stderr, "changed since plan check") || e.fake.CountRequests("POST /v1/playlists/") != writes {
		t.Fatalf("changed playlist: %s", r.stderr)
	}

	// A quota stop part way leaves a resumable apply.
	path = e.writePlan("b.json", map[string]any{"ops": []map[string]any{
		{"op": "add", "playlist": "Sunday Slow", "tracks": []string{uri(fakespotify.TrackFriday)}},
		{"op": "remove", "playlist": "Sunday Slow", "tracks": []string{uri(fakespotify.TrackBreak)}},
	}})
	e.ok("plan", "check", path)
	e.fake.Queue("DELETE", "/v1/playlists/"+sundayID+"/items", fakespotify.Response{Status: 429,
		Body: `{"error": {"status": 429, "message": "QUOTA_EXCEEDED"}}`, Header: map[string]string{"Retry-After": "3600"}})
	r := e.fail("plan", "apply", path)
	if r.code != exitRateLimit || !strings.Contains(r.stderr, "1 of 2 requests were made") || !strings.Contains(r.stderr, "fix: spindle plan apply") {
		t.Fatalf("quota stop: %d %s", r.code, r.stderr)
	}
	if r := e.fail("plan", "apply", path); r.code != exitRateLimit || !strings.Contains(r.stderr, "--force") {
		t.Fatalf("back-off not respected: %s", r.stderr)
	}
	var app plan.Applied
	e.jsonOK(&app, "plan", "apply", path, "--force")
	uris, _, _ := e.fakeItems(sundayID)
	if !app.Resumed || !slices.Equal(uris, []string{uri(fakespotify.TrackMaria), uri(fakespotify.TrackKerala), fakespotify.EpisodeURI, uri(fakespotify.TrackFriday)}) {
		t.Fatalf("resumed = %+v, %v", app, uris)
	}
	if n := e.fake.CountRequests("POST /v1/playlists/" + sundayID + "/items"); n != 1 {
		t.Fatalf("resume repeated the add: %d adds", n)
	}

	// Every problem is reported at once.
	path = e.writePlan("c.json", map[string]any{"ops": []map[string]any{
		{"op": "add", "playlist": "Sunday Slow", "tracks": []string{"6Ga9n1uOhK1T1F1oTeNFMw", uri(fakespotify.TrackMaria)}},
		{"op": "reorder", "playlist": "Sunday Slow", "tracks": []string{uri(fakespotify.TrackMaria)}},
		{"op": "remove", "playlist": "Nope", "tracks": []string{uri(fakespotify.TrackMaria)}},
		{"op": "shuffle"},
	}})
	// Schema problems are all reported, and stop the plan before it is
	// resolved against the library.
	r, ej := e.failJSON("plan", "check", path)
	if r.code != exitUsage || len(ej.Problems) != 2 || ej.Problems[0].Code != "invalid_uri" || *ej.Problems[0].Location.Pointer != "/ops/0/tracks/0" ||
		!strings.Contains(ej.Problems[1].Message, `"shuffle"`) || !slices.Equal(anyStrings(ej.Details["phases_run"]), []string{"syntax", "schema"}) {
		t.Fatalf("parse problems: %s", r.stderr)
	}
	path = e.writePlan("d.json", map[string]any{"ops": []map[string]any{
		{"op": "add", "playlist": "Sunday Slow", "tracks": []string{uri(fakespotify.TrackComing), uri(fakespotify.TrackMaria)}},
		{"op": "reorder", "playlist": "Sunday Slow", "tracks": []string{uri(fakespotify.TrackMaria)}},
		{"op": "remove", "playlist": "Nope", "tracks": []string{uri(fakespotify.TrackMaria)}},
	}})
	r, ej = e.failJSON("plan", "check", path)
	if len(ej.Problems) != 3 {
		t.Fatalf("problems: %s", r.stderr)
	}
	for i, want := range []string{"already in Sunday Slow", "must list every entry", `no playlist of yours is named "Nope"`} {
		if !strings.Contains(ej.Problems[i].Message, want) {
			t.Fatalf("problem %d = %+v, want %q", i, ej.Problems[i], want)
		}
	}
	if os.WriteFile(path, []byte(`{"ops": [{"op": "add", "uris": []}]}`), 0o644) != nil {
		t.Fatal("write")
	}
	if r := e.fail("plan", "check", path); !strings.Contains(r.stderr, `unknown key "uris"`) {
		t.Fatalf("unknown field: %s", r.stderr)
	}
}

func TestAudit(t *testing.T) {
	e := newCLI(t)
	e.login()
	e.seedLibrary()
	e.fake.Lock()
	p := e.fake.Playlist(sundayID)
	p.Items = append(p.Items, fakespotify.Item{URI: uri(fakespotify.TrackMaria), AddedAt: "2026-10-04T00:00:00Z", AddedBy: fakespotify.MeID})
	e.fake.Playlists = append(e.fake.Playlists, &fakespotify.Playlist{ID: "0EmptyPlaylist00000000", Name: "Empty", OwnerID: fakespotify.MeID, Snapshot: "snapE"})
	e.fake.Unlock()
	e.ok("sync")
	var au store.Audit
	e.jsonOK(&au, "audit", "--stale-days", "30")
	if au.Duplicates.Total != 1 || au.Duplicates.Items[0].Kind != "same track" || !slices.Equal(au.Duplicates.Items[0].Positions, []int{0, 3}) {
		t.Fatalf("duplicates = %+v", au.Duplicates)
	}
	if au.Unplaylisted.Total != 2 || au.Unplaylisted.Items[0].TrackID != fakespotify.TrackTexasSun {
		t.Fatalf("unplaylisted = %+v", au.Unplaylisted)
	}
	if au.Stale.Total != 2 || au.Stale.Items[0].Reason != "empty" {
		t.Fatalf("stale = %+v", au.Stale)
	}
	out := e.ok("audit")
	if !strings.Contains(out, "Duplicates in playlists (1)") || !strings.Contains(out, "Liked songs in no playlist (2)") {
		t.Fatalf("audit table:\n%s", out)
	}
}

func TestPlanChunksAndUnavailableEntries(t *testing.T) {
	e := newCLI(t)
	e.login()
	e.seedLibrary()
	ids := e.fake.AddSynthTracks(150)
	e.fake.Lock()
	for _, id := range ids {
		e.fake.SavedTracks = append(e.fake.SavedTracks, fakespotify.Saved{ID: id, AddedAt: "2026-01-01T00:00:00Z"})
	}
	e.fake.Unlock()
	e.ok("sync", "--artist-lookups", "0")
	tracks := make([]string, len(ids))
	for i, id := range ids {
		tracks[i] = uri(id)
	}
	plan1 := map[string]any{"ops": []map[string]any{
		{"op": "create", "name": "Big", "public": true},
		{"op": "add", "playlist": "Big", "tracks": tracks},
	}}
	data, _ := json.Marshal(plan1)
	e.stdin = string(data)
	var chk plan.CheckResult
	e.docOK("plan.check", &chk, "plan", "check", "-")
	if chk.Progress.SpotifyRequests.Total != 3 || chk.Playlists[0].AfterTrackCount != 150 || !chk.Playlists[0].Changes.Public.To ||
		chk.Source.Kind != "stdin" || chk.Source.Path != nil || e.fake.CountRequests("GET /v1/tracks/") != 0 {
		t.Fatalf("check = %+v", chk)
	}
	var app plan.Applied
	e.jsonOK(&app, "plan", "apply", "-")
	if got, _, _ := e.fakeItems(app.Playlists[0].ID); !slices.Equal(got, tracks) {
		t.Fatalf("150 tracks in %d entries", len(got))
	}

	// Unavailable entries shift positions, so positional changes are refused.
	e.fake.Lock()
	p := e.fake.Playlist(sundayID)
	p.Items = append(p.Items, fakespotify.Item{URI: "spotify:track:0000000000000000000gone", AddedAt: "2026-10-05T00:00:00Z"})
	p.Snapshot = e.fake.NewSnapshot()
	e.fake.Unlock()
	e.ok("sync", "--only", "playlists")
	e.ok("playlist", "manage", sundayID)
	path := e.writePlan("p.json", map[string]any{"ops": []map[string]any{
		{"op": "add", "playlist": sundayID, "tracks": []string{uri(fakespotify.TrackFriday)}, "position": 0},
		{"op": "add", "playlist": sundayID, "tracks": []string{uri(fakespotify.TrackBreak)}},
	}})
	if r := e.fail("plan", "check", path); !strings.Contains(r.stderr, "1 unavailable entries") || strings.Contains(r.stderr, "op 2") {
		t.Fatalf("unavailable entries: %s", r.stderr)
	}

	// No apply changed the playlist, so there is nothing to undo and no file
	// is written. Edits made in Spotify are not undoable.
	u := filepath.Join(t.TempDir(), "u.json")
	if r := e.fail("undo", sundayID, "-o", u); r.code != exitNotFound || !strings.Contains(r.stderr, "no plan apply changed Sunday Slow") {
		t.Fatalf("undo without an apply = %d %s", r.code, r.stderr)
	}
	if _, err := os.Stat(u); err == nil {
		t.Fatal("undo wrote a plan with nothing to undo")
	}
	if r := e.fail("undo", sundayID, "--to", "snapA", "-o", u); r.code != exitUsage {
		t.Fatalf("undo --to is gone: %d %s", r.code, r.stderr)
	}
}

func managedSunday(t *testing.T) *cliEnv {
	e := newCLI(t)
	e.login()
	e.seedLibrary()
	e.ok("sync")
	e.ok("playlist", "manage", sundayID)
	return e
}

func (e *cliEnv) planErrors(path string) []string {
	e.t.Helper()
	_, ej := e.failJSON("plan", "check", path)
	var out []string
	for _, p := range ej.Problems {
		out = append(out, *p.Location.Pointer+": "+p.Message)
	}
	return out
}

func TestPlanSetCreateTracksAndProblems(t *testing.T) {
	e := managedSunday(t)
	e.fake.Lock()
	p := e.fake.Playlist(sundayID)
	p.Items = append(p.Items, fakespotify.Item{URI: uri(fakespotify.TrackMaria), AddedAt: "2026-10-04T00:00:00Z", AddedBy: fakespotify.MeID})
	p.Snapshot = e.fake.NewSnapshot()
	e.fake.Playlists = append(e.fake.Playlists,
		&fakespotify.Playlist{ID: "0Chi11A000000000000000", Name: "Chill", OwnerID: fakespotify.MeID, Snapshot: "c1"},
		&fakespotify.Playlist{ID: "0Chi11B000000000000000", Name: "chill", OwnerID: fakespotify.MeID, Snapshot: "c2"})
	e.fake.Unlock()
	e.ok("sync", "--only", "playlists")

	probs := e.planErrors(e.writePlan("bad.json", map[string]any{"ops": []map[string]any{
		{"op": "remove", "playlist": sundayID, "tracks": []string{uri(fakespotify.TrackMaria)}},
		{"op": "add", "playlist": "Chill", "tracks": []string{uri(fakespotify.TrackMaria)}},
		{"op": "add", "playlist": sundayID, "tracks": []string{uri(fakespotify.TrackKerala)}},
		{"op": "rename", "playlist": sundayID, "name": "CHILL"},
		{"op": "reorder", "playlist": sundayID, "tracks": []string{uri(fakespotify.TrackKerala)}},
	}}))
	want := []string{
		`/ops/0/tracks/0: Khruangbin - Maria También is in Sunday Slow 2 times (positions 0, 3)`,
		`/ops/1/playlist: 2 playlists match "Chill" (0Chi11A000000000000000, 0Chi11B000000000000000) and the managed tie-break does not settle it`,
		`/ops/2/tracks/0: Bonobo - Kerala is already in Sunday Slow (position 1)`,
		`/ops/3/name: you already have a playlist named "CHILL" (0Chi11A000000000000000)`,
		`/ops/4/tracks: reorder must list every entry of Sunday Slow exactly once`, // the refused rename is not simulated
	}
	if len(probs) != len(want) {
		t.Fatalf("problems:\n%s", strings.Join(probs, "\n"))
	}
	for i := range want {
		if !strings.HasPrefix(probs[i], want[i]) {
			t.Fatalf("problem %d = %q, want %q", i, probs[i], want[i])
		}
	}
	if probs := e.planErrors(e.writePlan("uri.json", map[string]any{"ops": []map[string]any{
		{"op": "add", "playlist": sundayID, "tracks": []string{"spotify:track:abc-def-ghi-jkl-mno-pq"}},
	}})); len(probs) != 1 || !strings.HasPrefix(probs[0], `/ops/0/tracks/0: "spotify:track:abc-def-ghi-jkl-mno-pq" is not a track URI`) {
		t.Fatalf("bad URI: %q", probs)
	}
	syntax := filepath.Join(t.TempDir(), "syntax.json")
	os.WriteFile(syntax, []byte("{\n  \"ops\": [\n    {\"op\": \"add\",}\n  ]\n}\n"), 0o644)
	if r := e.fail("plan", "check", syntax); !strings.Contains(r.stderr, "line 3, column 18") {
		t.Fatalf("syntax error position: %s", r.stderr)
	}
	if r, ej := e.failJSON("plan", "check", filepath.Join(t.TempDir(), "missing.json")); r.code != exitUsage || ej.Code != "invalid_input" || ej.Details["reason"] != "not_found" {
		t.Fatalf("missing plan file: %d %s", r.code, r.stderr)
	}

	// set keeps one copy of a duplicate; create takes tracks.
	path := e.writePlan("set.json", map[string]any{"ops": []map[string]any{
		{"op": "set", "playlist": sundayID, "tracks": []string{uri(fakespotify.TrackMaria), uri(fakespotify.TrackKerala), fakespotify.EpisodeURI}},
		{"op": "create", "name": "Mixed", "tracks": []string{uri(fakespotify.TrackFriday), uri(fakespotify.TrackMaria)}},
	}})
	var chk plan.CheckResult
	e.docOK("plan.check", &chk, "plan", "check", path)
	if chk.Progress.SpotifyRequests.Total != 5 || chk.Playlists[0].AfterTrackCount != 3 || chk.Playlists[1].AfterTrackCount != 2 {
		t.Fatalf("set check = %+v", chk)
	}
	var app plan.Applied
	e.jsonOK(&app, "plan", "apply", path)
	if uris, _, _ := e.fakeItems(sundayID); !slices.Equal(uris, []string{uri(fakespotify.TrackMaria), uri(fakespotify.TrackKerala), fakespotify.EpisodeURI}) || len(app.Warnings) != 0 {
		t.Fatalf("after set: %v %v", uris, app.Warnings)
	}
	if uris, _, _ := e.fakeItems(app.Playlists[1].ID); !slices.Equal(uris, []string{uri(fakespotify.TrackFriday), uri(fakespotify.TrackMaria)}) {
		t.Fatalf("created with tracks: %v", uris)
	}

	// undo --plan restores every playlist the apply changed.
	undoPath := filepath.Join(t.TempDir(), "undo.json")
	var undone undoJSON
	e.jsonOK(&undone, "undo", "--plan", strconv.FormatInt(app.PlanID, 10), "-o", undoPath)
	if len(undone.Playlists) != 2 || len(undone.Plan.Ops) != 2 {
		t.Fatalf("undo --plan = %+v", undone)
	}
	e.ok("plan", "check", undoPath)
	e.ok("plan", "apply", undoPath)
	if uris, _, _ := e.fakeItems(sundayID); !slices.Equal(uris, []string{uri(fakespotify.TrackMaria), uri(fakespotify.TrackKerala), fakespotify.EpisodeURI, uri(fakespotify.TrackMaria)}) {
		t.Fatalf("sunday after undo --plan: %v", uris)
	}
	e.fake.Lock()
	gone := e.fake.Playlist(app.Playlists[1].ID).Unfollowed
	e.fake.Unlock()
	if !gone {
		t.Fatal("undo --plan did not delete the playlist the apply created")
	}
	var log store.List[store.PlanLogEntry]
	e.jsonOK(&log, "plan", "log", "--applies")
	if log.Total != 2 || log.Items[0].Status != "ok" || log.Items[1].ID != app.PlanID || log.Items[0].Description == "" {
		t.Fatalf("plan log = %+v", log)
	}
	if r := e.fail("playlist", "manage", "sun"); r.code != exitNotFound || !strings.Contains(r.stderr, "no playlist named exactly") {
		t.Fatalf("manage by part of a name: %d %s", r.code, r.stderr)
	}
}

func TestPlanApplyRecovers(t *testing.T) {
	e := managedSunday(t)
	twoOps := e.writePlan("two.json", map[string]any{"ops": []map[string]any{
		{"op": "add", "playlist": sundayID, "tracks": []string{uri(fakespotify.TrackFriday)}},
		{"op": "remove", "playlist": sundayID, "tracks": []string{uri(fakespotify.TrackKerala)}},
	}})
	e.ok("plan", "check", twoOps)

	// Interrupted while Spotify made the add: the resume sees the add in the
	// playlist and does not send it again.
	ctx, cancel := context.WithCancel(context.Background())
	e.fake.Lock()
	e.fake.OnRequest = func(method, path string) {
		if method == "POST" && strings.HasSuffix(path, "/items") {
			cancel()
		}
	}
	e.fake.Unlock()
	var out, errb bytes.Buffer
	code := e.app(&out, &errb).run(ctx, []string{"plan", "apply", twoOps})
	e.fake.Lock()
	e.fake.OnRequest = nil
	e.fake.Unlock()
	if code == 0 || !strings.Contains(errb.String(), "fix: spindle plan apply") {
		t.Fatalf("interrupted apply: %d %s", code, errb.String())
	}
	var app plan.Applied
	e.jsonOK(&app, "plan", "apply", twoOps)
	uris, _, _ := e.fakeItems(sundayID)
	if !app.Resumed || !slices.Equal(uris, []string{uri(fakespotify.TrackMaria), fakespotify.EpisodeURI, uri(fakespotify.TrackFriday)}) ||
		e.fake.CountRequests("POST /v1/playlists/"+sundayID+"/items") != 1 {
		t.Fatalf("resume after interrupt: %+v %v", app, uris)
	}

	// A refused create is simply sent again.
	refused := e.writePlan("refused.json", map[string]any{"ops": []map[string]any{{"op": "create", "name": "Refused"}}})
	e.ok("plan", "check", refused)
	e.fake.Queue("POST", "/v1/me/playlists", fakespotify.Response{Status: 400, Body: `{"error": {"status": 400, "message": "Bad request"}}`})
	e.fail("plan", "apply", refused)
	lists := e.fake.CountRequests("GET /v1/me/playlists")
	e.ok("plan", "apply", refused)
	if e.fake.CountRequests("GET /v1/me/playlists") != lists+1 || e.fake.CountRequests("POST /v1/me/playlists") != 2 {
		t.Fatal("a refused create was not simply sent again (one list for the name check)")
	}

	// A create whose answer was lost is not made twice: a playlist of yours
	// that is not new and empty is never adopted, and the create is only
	// sent again on request; the one that is, is adopted.
	create := e.writePlan("create.json", map[string]any{"ops": []map[string]any{
		{"op": "create", "name": "Focus", "tracks": []string{uri(fakespotify.TrackKerala)}},
	}})
	e.ok("plan", "check", create)
	creates := e.fake.CountRequests("POST /v1/me/playlists")
	e.fake.Queue("POST", "/v1/me/playlists", fakespotify.Response{Status: 502, Body: `{"error": {"status": 502, "message": "Bad gateway"}}`})
	if r := e.fail("plan", "apply", create); r.code != exitRateLimit || !strings.Contains(r.stderr, "fix: spindle plan apply") {
		t.Fatalf("lost create: %d %s", r.code, r.stderr)
	}
	e.fake.Lock()
	mine := &fakespotify.Playlist{ID: "0MyFocus00000000000000", Name: "Focus", OwnerID: fakespotify.MeID, Snapshot: e.fake.NewSnapshot(),
		Items: []fakespotify.Item{{URI: uri(fakespotify.TrackFriday), AddedAt: "2026-11-30T00:00:00Z", AddedBy: fakespotify.MeID}}}
	e.fake.Playlists = append(e.fake.Playlists, mine)
	e.fake.Unlock()
	if r := e.fail("plan", "apply", create); !strings.Contains(r.stderr, "no new, empty playlist of yours by that name") || !strings.Contains(r.stderr, "--resend-create") {
		t.Fatalf("non-empty same-name playlist: %s", r.stderr)
	}
	e.fake.Lock()
	e.fake.Playlists = append(e.fake.Playlists, &fakespotify.Playlist{ID: "0Focus0000000000000000", Name: "Focus", OwnerID: fakespotify.MeID, Snapshot: e.fake.NewSnapshot()})
	e.fake.Unlock()
	e.jsonOK(&app, "plan", "apply", create)
	if mine := e.fake.Playlist("0MyFocus00000000000000"); len(mine.Items) != 1 {
		t.Fatal("the user's own playlist was changed")
	}
	if uris, _, _ := e.fakeItems("0Focus0000000000000000"); !app.Resumed || app.Playlists[0].ID != "0Focus0000000000000000" ||
		!slices.Equal(uris, []string{uri(fakespotify.TrackKerala)}) || e.fake.CountRequests("POST /v1/me/playlists") != creates+1 {
		t.Fatalf("adopted create: %+v %v", app, uris)
	}

	// A name taken since the check is refused at apply.
	gym := e.writePlan("gym.json", map[string]any{"ops": []map[string]any{{"op": "create", "name": "Gym"}}})
	e.ok("plan", "check", gym)
	e.fake.Lock()
	e.fake.Playlists = append(e.fake.Playlists, &fakespotify.Playlist{ID: "0Gym000000000000000000", Name: "Gym", OwnerID: fakespotify.MeID, Snapshot: "g1"})
	e.fake.Unlock()
	if r := e.fail("plan", "apply", gym); !strings.Contains(r.stderr, `you have a playlist named "Gym" by now`) {
		t.Fatalf("taken name: %s", r.stderr)
	}

	// A refused write is an access problem, not something to undo.
	rm := e.writePlan("rm.json", map[string]any{"ops": []map[string]any{
		{"op": "remove", "playlist": sundayID, "tracks": []string{uri(fakespotify.TrackMaria)}},
	}})
	e.ok("plan", "check", rm)
	e.fake.Queue("DELETE", "/v1/playlists/"+sundayID+"/items", fakespotify.Response{Status: 403, Body: `{"error": {"status": 403, "message": "Forbidden"}}`})
	if r := e.fail("plan", "apply", rm); r.code != exitAuth || !strings.Contains(r.stderr, "fix: spindle auth status") {
		t.Fatalf("403 on apply: %d %s", r.code, r.stderr)
	}

	// A plan that changes nothing is not what undo restores.
	same := e.writePlan("same.json", map[string]any{"ops": []map[string]any{
		{"op": "reorder", "playlist": sundayID, "tracks": []string{uri(fakespotify.TrackMaria), fakespotify.EpisodeURI, uri(fakespotify.TrackFriday)}},
	}})
	e.ok("plan", "check", same)
	e.ok("plan", "apply", same)
	var undone undoJSON
	e.jsonOK(&undone, "undo", sundayID, "-o", filepath.Join(t.TempDir(), "u.json"))
	if un := undone.Playlists[0]; un.ToSnapshot != "snapA" || un.Adds != 1 || un.Removes != 1 {
		t.Fatalf("undo after a no-op apply = %+v", undone)
	}

	// A playlist renamed in Spotify since the last sync is not matched by
	// its old name.
	e.fake.Lock()
	p := e.fake.Playlist(sundayID)
	p.Name, p.Snapshot = "Old", e.fake.NewSnapshot()
	e.fake.Unlock()
	probs := e.planErrors(e.writePlan("stale.json", map[string]any{"ops": []map[string]any{
		{"op": "add", "playlist": "Sunday Slow", "tracks": []string{uri(fakespotify.TrackKerala)}},
	}}))
	if len(probs) != 1 || !strings.Contains(probs[0], `"Sunday Slow" is now named "Old"`) {
		t.Fatalf("stale name: %v", probs)
	}
}

func TestPlanApplyEdgeCases(t *testing.T) {
	// Without a playlists sync spindle does not know the user's ID; it asks
	// Spotify before deciding about a create whose outcome is unknown, and
	// sends it again only on request.
	e := newCLI(t)
	e.login()
	e.seedLibrary()
	e.ok("sync", "--only", "library")
	create := e.writePlan("create.json", map[string]any{"ops": []map[string]any{{"op": "create", "name": "Focus"}}})
	e.ok("plan", "check", create)
	e.fake.Queue("POST", "/v1/me/playlists", fakespotify.Response{Status: 502, Body: `{"error": {"status": 502, "message": "Bad gateway"}}`})
	e.fail("plan", "apply", create)
	if r := e.fail("plan", "apply", create); !strings.Contains(r.stderr, "plan apply --resend-create") || !slices.Contains(e.fake.RequestLog(), "GET /v1/me") {
		t.Fatalf("unknown create without me.id: %s", r.stderr)
	}
	e.ok("plan", "apply", "--resend-create", create)
	if e.fake.CountRequests("POST /v1/me/playlists") != 2 {
		t.Fatal("--resend-create did not send the create again")
	}

	// An unavailable entry that appears after the check shifts every
	// position, so the apply is refused even though the playable entries
	// match.
	e = managedSunday(t)
	reorder := e.writePlan("reorder.json", map[string]any{"ops": []map[string]any{
		{"op": "reorder", "playlist": sundayID, "tracks": []string{fakespotify.EpisodeURI, uri(fakespotify.TrackKerala), uri(fakespotify.TrackMaria)}},
	}})
	e.ok("plan", "check", reorder)
	e.fake.Lock()
	p := e.fake.Playlist(sundayID)
	p.Items = append([]fakespotify.Item{{URI: "spotify:track:0000000000000000000gone", AddedAt: "2026-10-05T00:00:00Z"}}, p.Items...)
	p.Snapshot = e.fake.NewSnapshot()
	e.fake.Unlock()
	if r := e.fail("plan", "apply", reorder); !strings.Contains(r.stderr, "changed since plan check") {
		t.Fatalf("shifted positions: %s", r.stderr)
	}

	// Undo to before an apply, when the playlist has since gained a copy of a
	// local file, keeps the extra copy: removing one would remove them all,
	// and none can be re-added.
	e = newCLI(t)
	e.login()
	e.seedLibrary()
	set := func(list ...string) string {
		e.fake.Lock()
		defer e.fake.Unlock()
		p := e.fake.Playlist(sundayID)
		p.Items = nil
		for _, u := range list {
			p.Items = append(p.Items, fakespotify.Item{URI: u, AddedAt: "2026-01-01T00:00:00Z", AddedBy: fakespotify.MeID})
		}
		p.Snapshot = e.fake.NewSnapshot()
		return p.Snapshot
	}
	set(fakespotify.LocalURI, uri(fakespotify.TrackMaria))
	e.ok("sync")
	e.ok("playlist", "manage", sundayID)
	first := e.writePlan("first.json", map[string]any{"ops": []map[string]any{
		{"op": "add", "playlist": sundayID, "tracks": []string{uri(fakespotify.TrackKerala)}, "position": 0},
	}})
	e.ok("plan", "check", first)
	e.ok("plan", "apply", first)
	set(uri(fakespotify.TrackKerala), fakespotify.LocalURI, uri(fakespotify.TrackMaria), fakespotify.LocalURI)
	undo := filepath.Join(t.TempDir(), "u.json")
	var undone undoJSON
	e.jsonOK(&undone, "undo", sundayID, "-o", undo)
	if u := undone.Playlists[0]; !slices.Equal(u.KeptCopies, []string{fakespotify.LocalURI}) || u.Removes != 1 {
		t.Fatalf("undo with extra local copies = %+v", u)
	}
	e.ok("plan", "check", undo)
	e.ok("plan", "apply", undo)
	if uris, _, _ := e.fakeItems(sundayID); !slices.Equal(uris, []string{fakespotify.LocalURI, fakespotify.LocalURI, uri(fakespotify.TrackMaria)}) {
		t.Fatalf("after undo: %v", uris)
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
	var app plan.Applied
	e.jsonOK(&app, "plan", "apply", path)
	n := 0
	e.fake.Lock()
	for _, p := range e.fake.Playlists {
		if p.Name == "Focus" {
			n++
		}
	}
	e.fake.Unlock()
	if uris, _, _ := e.fakeItems(app.Playlists[0].ID); n != 1 || !app.Resumed || !slices.Equal(uris, []string{uri(fakespotify.TrackMaria)}) {
		t.Fatalf("after a crash during create: %d Focus, %+v, %v", n, app, uris)
	}
}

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

			var app plan.Applied
			e.jsonOK(&app, "plan", "apply", path)
			if len(e.sleeps) != tc.waits {
				t.Fatalf("waited %v", e.sleeps)
			}
			if tc.caughtUp {
				if len(app.Warnings) != 0 || app.Playlists[0].Tracks != 4 {
					t.Fatalf("apply = %+v", app)
				}
				return
			}
			if len(app.Warnings) != 1 || !strings.Contains(app.Warnings[0], "still shows Sunday Slow as it was before this apply after waiting 59s") {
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
		var app plan.Applied
		e.jsonOK(&app, "plan", "apply", path)
		return app.PlanID
	}
	first := apply("first.json", fakespotify.TrackFriday)
	second := apply("second.json", fakespotify.TrackBreak)

	out := filepath.Join(t.TempDir(), "undo-first.json")
	var undone undoJSON
	e.jsonOK(&undone, "undo", "--plan", strconv.FormatInt(first, 10), "-o", out)
	u := undone.Playlists[0]
	if u.FromPlan != first || !slices.Equal(u.Later, []int64{second}) || u.Removes != 2 ||
		!slices.Equal(undone.Plan.Ops[0].Tracks, start) {
		t.Fatalf("undo --plan %d = %+v, ops %+v", first, u, undone.Plan.Ops)
	}
	if text := e.ok("undo", "--plan", strconv.FormatInt(first, 10), "-o", out); !strings.Contains(text, "also undoes what later applies changed: "+strconv.FormatInt(second, 10)) {
		t.Fatalf("undo output does not list the later apply:\n%s", text)
	}

	// Undoing the playlist picks its latest apply, which nothing came after.
	e.jsonOK(&undone, "undo", sundayID, "-o", out)
	if u := undone.Playlists[0]; u.FromPlan != second || len(u.Later) != 0 || u.Removes != 1 {
		t.Fatalf("undo %s = %+v", sundayID, u)
	}
}

// anyStrings is a decoded JSON array of strings.
func anyStrings(v any) []string {
	xs, _ := v.([]any)
	out := make([]string, len(xs))
	for i, x := range xs {
		out[i], _ = x.(string)
	}
	return out
}
