package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/michaelyang12/spindle/internal/fakespotify"
	"github.com/michaelyang12/spindle/internal/plan"
	"github.com/michaelyang12/spindle/internal/spotify"
	"github.com/michaelyang12/spindle/internal/store"
)

const sundayID = "6aWdjOr3Bf3yLeNhHnXmV1"

func (e *cliEnv) writePlan(name string, v any) string {
	e.t.Helper()
	data, err := json.Marshal(v)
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
	var ej errorJSON
	r := e.fail("plan", "check", path, "--json")
	if err := json.Unmarshal([]byte(r.stderr), &ej); err != nil || r.code != exitUsage || len(ej.Problems) != 4 ||
		ej.Problems[0].Where != "op 3 (add)" || ej.Fix != "spindle playlist manage "+sundayID {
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

	var chk plan.Checked
	e.jsonOK(&chk, "plan", "check", path)
	if chk.Requests != 6 || len(chk.Playlists) != 2 || e.fake.CountRequests("POST ") != before {
		t.Fatalf("check = %+v", chk)
	}
	newPl, sunday := chk.Playlists[0], chk.Playlists[1]
	if !newPl.New || newPl.After != 2 || newPl.Added[1].Name != "Coming Home" || *newPl.Public ||
		sunday.ID != sundayID || sunday.Name != "Sunday Morning" || sunday.RenamedFrom != "Sunday Slow" || sunday.Before != 3 || sunday.After != 3 ||
		len(sunday.Added) != 1 || sunday.Added[0].Position != 2 || len(sunday.Removed) != 1 || sunday.Removed[0].Name != "Kerala" || sunday.Moves != 1 {
		t.Fatalf("check playlists = %+v", chk.Playlists)
	}
	if e.fake.CountRequests("GET /v1/tracks/"+fakespotify.TrackComing) != lookups+1 {
		t.Fatal("a track not stored locally was not looked up")
	}
	out = e.ok("plan", "check", path)
	for _, want := range []string{"Late Night Soul  (new, private)", "+   2  Leon Bridges - Coming Home", `renamed from "Sunday Slow"`,
		"3 -> 3 tracks: 1 added, 1 removed, reordered with 1 moves", "-   2  Bonobo - Kerala", "6 Spotify requests. Apply with: spindle plan apply"} {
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
	var hist store.List[store.Snapshot]
	e.jsonOK(&hist, "playlist", "history", "Sunday Morning")
	if hist.Total != 2 || !hist.Items[0].Current || hist.Items[0].Source != "plan" || hist.Items[0].PlanID == nil || *hist.Items[0].PlanID != app.PlanID {
		t.Fatalf("history = %+v", hist)
	}

	// Undo writes a plan that restores the playlist; applying it does.
	undoPath := filepath.Join(t.TempDir(), "undo.json")
	var un struct {
		plan.UndoInfo
		Path string `json:"path"`
	}
	e.jsonOK(&un, "undo", "Sunday Morning", "-o", undoPath)
	if un.ToSnapshot != "snapA" || un.FromPlan != app.PlanID || un.Removes != 1 || un.Adds != 1 || !un.Reorder || !un.Rename {
		t.Fatalf("undo = %+v", un)
	}
	e.ok("plan", "check", undoPath)
	e.ok("plan", "apply", undoPath)
	uris, added, name = e.fakeItems(sundayID)
	if name != "Sunday Slow" || !slices.Equal(uris, []string{uri(fakespotify.TrackMaria), uri(fakespotify.TrackKerala), fakespotify.EpisodeURI}) ||
		added[uri(fakespotify.TrackMaria)] != "2026-10-01T00:00:00Z" {
		t.Fatalf("sunday after undo = %s %v %v", name, uris, added)
	}
	e.jsonOK(&un, "undo", newID, "-o", undoPath)
	if un.ToSnapshot != "" || un.Removes != 2 {
		t.Fatalf("undo created = %+v", un)
	}
	if r := e.fail("undo", sundayID); r.code != exitUsage {
		t.Fatalf("undo without -o: %s", r.stderr)
	}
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
	var ej errorJSON
	r = e.fail("plan", "check", path, "--json")
	if err := json.Unmarshal([]byte(r.stderr), &ej); err != nil || r.code != exitUsage || len(ej.Problems) != 1 || !strings.Contains(ej.Problems[0].Error, `unknown op "shuffle"`) {
		t.Fatalf("parse problems: %s", r.stderr)
	}
	path = e.writePlan("d.json", map[string]any{"ops": []map[string]any{
		{"op": "add", "playlist": "Sunday Slow", "tracks": []string{"6Ga9n1uOhK1T1F1oTeNFMw", uri(fakespotify.TrackMaria)}},
		{"op": "reorder", "playlist": "Sunday Slow", "tracks": []string{uri(fakespotify.TrackMaria)}},
		{"op": "remove", "playlist": "Nope", "tracks": []string{uri(fakespotify.TrackMaria)}},
	}})
	r = e.fail("plan", "check", path, "--json")
	if err := json.Unmarshal([]byte(r.stderr), &ej); err != nil || len(ej.Problems) != 4 {
		t.Fatalf("problems: %s", r.stderr)
	}
	for i, want := range []string{"is not a track URI", "already in Sunday Slow", "must list every entry", `no playlist of yours is named "Nope"`} {
		if !strings.Contains(ej.Problems[i].Error, want) {
			t.Fatalf("problem %d = %+v, want %q", i, ej.Problems[i], want)
		}
	}
	if os.WriteFile(path, []byte(`{"ops": [{"op": "add", "uris": []}]}`), 0o644) != nil {
		t.Fatal("write")
	}
	if r := e.fail("plan", "check", path); !strings.Contains(r.stderr, `unknown field "uris"`) {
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
	var chk plan.Checked
	e.jsonOK(&chk, "plan", "check", "-")
	if chk.Requests != 3 || chk.Playlists[0].After != 150 || !*chk.Playlists[0].Public || e.fake.CountRequests("GET /v1/tracks/") != 0 {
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

	var hist store.List[store.Snapshot]
	e.jsonOK(&hist, "playlist", "history", sundayID)
	if hist.Total != 2 || hist.Items[1].SnapshotID != "snapA" {
		t.Fatalf("history = %+v", hist)
	}
	var un plan.UndoInfo
	e.jsonOK(&un, "undo", sundayID, "--to", "snapA", "-o", filepath.Join(t.TempDir(), "u.json"))
	if un.ToSnapshot != "snapA" || un.FromPlan != 0 || un.Removes != 0 || un.Adds != 0 {
		t.Fatalf("undo --to = %+v", un)
	}
	e.jsonOK(&un, "undo", sundayID, "--to", hist.Items[0].SnapshotID[:8], "-o", filepath.Join(t.TempDir(), "u.json"))
	if un.ToSnapshot != hist.Items[0].SnapshotID {
		t.Fatalf("undo --to prefix = %+v", un)
	}
	if r := e.fail("undo", sundayID, "--to", "zz", "-o", "x.json"); r.code != exitUsage {
		t.Fatalf("short prefix: %s", r.stderr)
	}
}
