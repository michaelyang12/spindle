package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/michaelyang12/spindle/internal/fakespotify"
	"github.com/michaelyang12/spindle/internal/job"
	"github.com/michaelyang12/spindle/internal/store"
)

const mesaID = "4MesaPlaylistAAAAAAAAA"

// seedMesa adds a second playlist of the user's: Maria (already in Sunday
// Slow), Texas Sun twice, and Friday.
func (e *cliEnv) seedMesa() {
	f := e.fake
	f.Lock()
	defer f.Unlock()
	item := func(id string) fakespotify.Item {
		return fakespotify.Item{URI: uri(id), AddedAt: "2026-11-01T00:00:00Z", AddedBy: fakespotify.MeID}
	}
	f.Playlists = append(f.Playlists, &fakespotify.Playlist{ID: mesaID, Name: "Mesa", OwnerID: fakespotify.MeID, Snapshot: "mesaA",
		Items: []fakespotify.Item{item(fakespotify.TrackMaria), item(fakespotify.TrackTexasSun), item(fakespotify.TrackTexasSun), item(fakespotify.TrackFriday)}})
}

// appendFake adds a track to a fake playlist as an edit in the Spotify app
// would.
func (e *cliEnv) appendFake(playlistID, trackID string) {
	f := e.fake
	f.Lock()
	defer f.Unlock()
	p := f.Playlist(playlistID)
	p.Items = append(p.Items, fakespotify.Item{URI: uri(trackID), AddedAt: "2026-12-01T00:00:00Z", AddedBy: fakespotify.MeID})
	p.Snapshot = f.NewSnapshot()
}

func (e *cliEnv) dropFake(playlistID, trackID string) {
	f := e.fake
	f.Lock()
	defer f.Unlock()
	p := f.Playlist(playlistID)
	p.Items = slices.DeleteFunc(p.Items, func(it fakespotify.Item) bool { return it.URI == uri(trackID) })
	p.Snapshot = f.NewSnapshot()
}

func mesaJob(limits map[string]int) map[string]any {
	j := map[string]any{
		"name": "mesa-into-sunday", "every": "12h",
		"params": map[string]any{"mesa": "playlist:Mesa"},
		"steps": []map[string]any{{"op": "add", "playlist": "Sunday Slow",
			"tracks": map[string]string{"sql": "SELECT uri FROM playlist_current WHERE playlist_id = :mesa ORDER BY position"}}},
	}
	if limits != nil {
		j["limits"] = limits
	}
	return j
}

type tickJSON struct {
	Jobs []job.Result `json:"jobs"`
}

func TestJobCopiesAPlaylistOnSchedule(t *testing.T) {
	e := newCLI(t)
	e.login()
	e.seedLibrary()
	e.seedMesa()
	e.ok("sync")
	path := e.writePlan("mesa.json", mesaJob(nil))

	// The target must be managed; the fix says how.
	var ej errorJSON
	r := e.fail("job", "add", path, "--json")
	if err := json.Unmarshal([]byte(r.stderr), &ej); err != nil || r.code != exitUsage || ej.Fix != "spindle playlist manage "+sundayID {
		t.Fatalf("unmanaged target: %d %s", r.code, r.stderr)
	}
	e.ok("playlist", "manage", "Sunday Slow")

	// Adding dry-runs it: Maria is already there, Texas Sun is listed once.
	writes := e.fake.CountRequests("POST ") + e.fake.CountRequests("DELETE ") + e.fake.CountRequests("PUT ")
	var added struct {
		Job    store.Job  `json:"job"`
		DryRun job.Result `json:"dry_run"`
	}
	e.jsonOK(&added, "job", "add", path)
	if added.Job.State != store.JobDisabled || added.DryRun.Outcome != job.DryRun || added.DryRun.Added != 2 {
		t.Fatalf("job add = %+v", added)
	}
	if n := e.fake.CountRequests("POST ") + e.fake.CountRequests("DELETE ") + e.fake.CountRequests("PUT "); n != writes {
		t.Fatal("job add wrote to Spotify")
	}
	out := e.ok("job", "add", path)
	for _, want := range []string{"Job mesa-into-sunday unchanged (disabled)", "step 1: add Sunday Slow", "Running it now would add 2 and remove 0",
		"Texas Sun", "turn it on with: spindle job enable mesa-into-sunday"} {
		if !strings.Contains(out, want) {
			t.Fatalf("job add output lacks %q:\n%s", want, out)
		}
	}

	// Disabled jobs do not run.
	var tk tickJSON
	e.jsonOK(&tk, "tick")
	if len(tk.Jobs) != 0 {
		t.Fatalf("tick ran a disabled job: %+v", tk.Jobs)
	}
	e.ok("job", "enable", "mesa-into-sunday")
	e.jsonOK(&tk, "tick")
	if len(tk.Jobs) != 1 || tk.Jobs[0].Outcome != job.Applied || tk.Jobs[0].Added != 2 || tk.Jobs[0].PlanID == 0 {
		t.Fatalf("tick = %+v", tk.Jobs)
	}
	uris, _, _ := e.fakeItems(sundayID)
	if len(uris) != 5 || uris[3] != uri(fakespotify.TrackTexasSun) || uris[4] != uri(fakespotify.TrackFriday) {
		t.Fatalf("sunday after the job = %v", uris)
	}
	var log store.List[store.PlanLogEntry]
	e.jsonOK(&log, "plan", "log", "--applies")
	if log.Items[0].File != "job:mesa-into-sunday" || !strings.HasPrefix(log.Items[0].Description, "job mesa-into-sunday (") {
		t.Fatalf("plan log = %+v", log.Items[0])
	}

	// Not due again for 12 hours; a run now finds nothing, without calling
	// Spotify.
	e.jsonOK(&tk, "tick")
	if len(tk.Jobs) != 0 {
		t.Fatalf("tick ran a job that is not due: %+v", tk.Jobs)
	}
	calls := len(e.fake.RequestLog())
	var res job.Result
	e.jsonOK(&res, "job", "run", "mesa-into-sunday")
	if res.Outcome != job.Nothing || len(e.fake.RequestLog()) != calls {
		t.Fatalf("idle run = %+v, %d calls", res, len(e.fake.RequestLog())-calls)
	}

	// A track removed from the target by hand stays out; a new one in the
	// source is copied.
	e.dropFake(sundayID, fakespotify.TrackTexasSun)
	e.appendFake(mesaID, fakespotify.TrackComing)
	e.ok("sync", "--only", "playlists")
	e.jsonOK(&res, "job", "run", "mesa-into-sunday")
	if res.Outcome != job.Applied || res.Added != 1 || res.Check.Playlists[0].Added[0].URI != uri(fakespotify.TrackComing) {
		t.Fatalf("second run = %+v", res)
	}

	// A track the user added to the target since the last sync is left out
	// by the check, which reads the playlist fresh.
	e.appendFake(mesaID, fakespotify.TrackPromises)
	e.ok("sync", "--only", "playlists")
	e.appendFake(sundayID, fakespotify.TrackPromises)
	writes = e.fake.CountRequests("POST ")
	e.jsonOK(&res, "job", "run", "mesa-into-sunday")
	if res.Outcome != job.Nothing || e.fake.CountRequests("POST ") != writes {
		t.Fatalf("stale view run = %+v", res)
	}

	// A changed definition is disabled until enabled again; a run over its
	// limits applies nothing and leaves a plan to review.
	path = e.writePlan("mesa.json", mesaJob(map[string]int{"max_added": 0}))
	e.jsonOK(&added, "job", "add", path)
	if added.Job.State != store.JobDisabled || added.DryRun.Outcome != job.Nothing {
		t.Fatalf("changed job = %+v", added)
	}
	e.appendFake(mesaID, fakespotify.TrackLoveSong)
	e.ok("sync", "--only", "playlists")
	before, _, _ := e.fakeItems(sundayID)
	e.jsonOK(&res, "job", "run", "mesa-into-sunday")
	if res.Outcome != job.OverLimit || res.ReviewFile == "" || res.Fix != "spindle job run mesa-into-sunday --ignore-limits" {
		t.Fatalf("over limit = %+v", res)
	}
	if after, _, _ := e.fakeItems(sundayID); !slices.Equal(after, before) {
		t.Fatal("a run over its limits changed the playlist")
	}
	if data, err := os.ReadFile(res.ReviewFile); err != nil || !strings.Contains(string(data), fakespotify.TrackLoveSong) ||
		filepath.Dir(res.ReviewFile) != filepath.Join(e.paths.DataDir, "plans") {
		t.Fatalf("review file %s: %v %s", res.ReviewFile, err, data)
	}
	review := res.ReviewFile
	e.jsonOK(&res, "job", "run", "mesa-into-sunday")
	if res.ReviewFile != review {
		t.Fatalf("the same changes wrote a second review file: %s", res.ReviewFile)
	}
	e.jsonOK(&res, "job", "run", "mesa-into-sunday", "--ignore-limits")
	if res.Outcome != job.Applied || res.Added != 1 {
		t.Fatalf("ignore limits = %+v", res)
	}

	// Failing runs pause an enabled job after three in a row.
	e.ok("job", "enable", "mesa-into-sunday")
	e.ok("playlist", "unmanage", "Sunday Slow")
	e.appendFake(mesaID, fakespotify.TrackCSide)
	e.ok("sync", "--only", "playlists")
	for i := range job.PauseAfter {
		r := e.fail("job", "run", "mesa-into-sunday", "--json")
		if err := json.Unmarshal([]byte(r.stderr), &ej); err != nil || r.code != exitUsage || ej.Fix != "spindle playlist manage "+sundayID {
			t.Fatalf("run %d of an unmanaged target: %d %s", i+1, r.code, r.stderr)
		}
	}
	var st struct {
		store.Job
		Runs []store.JobRun `json:"runs"`
	}
	e.jsonOK(&st, "job", "status", "mesa-into-sunday")
	if st.State != store.JobPaused || st.LastResult != job.Failed || len(st.Runs) < job.PauseAfter || st.Runs[0].Result != job.Failed {
		t.Fatalf("status after failures = %+v", st)
	}
	out = e.ok("job", "status")
	if !strings.Contains(out, "mesa-into-sunday") || !strings.Contains(out, "paused") {
		t.Fatalf("job status:\n%s", out)
	}

	e.ok("job", "rm", "mesa-into-sunday")
	if r := e.fail("job", "status", "mesa-into-sunday"); r.code != exitNotFound {
		t.Fatalf("status of a deleted job: %d %s", r.code, r.stderr)
	}
}

func TestJobAddRefusesBadQueriesAndNames(t *testing.T) {
	e := newCLI(t)
	e.login()
	e.seedLibrary()
	e.ok("sync")
	e.ok("playlist", "manage", "Sunday Slow")
	j := mesaJob(nil)
	j["params"] = map[string]any{"mesa": "playlist:No Such Playlist"}
	var ej errorJSON
	r := e.fail("job", "add", e.writePlan("missing.json", j), "--json")
	if err := json.Unmarshal([]byte(r.stderr), &ej); err != nil || r.code != exitUsage || len(ej.Problems) != 1 || ej.Problems[0].Where != "params.mesa" {
		t.Fatalf("unknown playlist: %s", r.stderr)
	}
	j = mesaJob(nil)
	delete(j, "params")
	j["steps"] = []map[string]any{{"op": "add", "playlist": "Sunday Slow", "tracks": map[string]string{"sql": "SELECT name FROM tracks"}}}
	r = e.fail("job", "add", e.writePlan("nouri.json", j))
	if !strings.Contains(r.stderr, "must return a uri column (it returns name)") {
		t.Fatalf("no uri column: %s", r.stderr)
	}
	if r := e.fail("job", "add", filepath.Join(t.TempDir(), "none.json")); r.code != exitNotFound {
		t.Fatalf("missing file: %d %s", r.code, r.stderr)
	}
}

func TestJobResumesAStoppedApplyAndLogsQuietly(t *testing.T) {
	e := newCLI(t)
	e.login()
	e.seedLibrary()
	e.seedMesa()
	e.ok("sync")
	e.ok("playlist", "manage", "Sunday Slow")
	j := mesaJob(nil)
	j["every"] = "sync"
	e.ok("job", "add", e.writePlan("mesa.json", j))
	e.ok("job", "enable", "mesa-into-sunday")

	// Spotify rate-limits the add: the run is skipped, not failed, and the
	// stopped apply waits.
	e.fake.Queue("POST", "/v1/playlists/"+sundayID+"/items", fakespotify.Response{Status: 429,
		Body: `{"error": {"status": 429, "message": "QUOTA_EXCEEDED"}}`, Header: map[string]string{"Retry-After": "3600"}})
	r := e.run("tick", "--quiet")
	logged, _ := os.ReadFile(e.paths.LogFile())
	if r.code != 0 || !strings.Contains(r.stderr, "job mesa-into-sunday: skipped: ") {
		t.Fatalf("tick during a rate limit: %d %s %s", r.code, r.stderr, logged)
	}
	var st store.Job
	e.jsonOK(&st, "job", "status", "mesa-into-sunday")
	if st.LastRunAt != "" || st.Failures != 0 {
		t.Fatalf("a skipped run counted: %+v", st)
	}
	var log store.List[store.PlanLogEntry]
	e.jsonOK(&log, "plan", "log", "--applies")
	if len(log.Items) != 1 || !log.Items[0].Resumable {
		t.Fatalf("plan log = %+v", log.Items)
	}

	// Once the back-off is over the next run finishes it.
	e.exec(`DELETE FROM sync_state WHERE key LIKE 'ratelimit.%'`)
	r = e.run("tick", "--quiet")
	if r.code != 0 || !strings.Contains(r.stderr, "job mesa-into-sunday: added ") {
		t.Fatalf("tick after the back-off: %d %s", r.code, r.stderr)
	}
	uris, _, _ := e.fakeItems(sundayID)
	if !slices.Contains(uris, uri(fakespotify.TrackTexasSun)) || !slices.Contains(uris, uri(fakespotify.TrackFriday)) || len(uris) != 5 {
		t.Fatalf("sunday after resume = %v", uris)
	}
	if n := e.fake.CountRequests("POST /v1/playlists/" + sundayID + "/items"); n != 2 {
		t.Fatalf("adds sent = %d, want the refused one and the resumed one", n)
	}
	e.jsonOK(&log, "plan", "log", "--applies")
	if len(log.Items) != 1 || log.Items[0].Status != "ok" {
		t.Fatalf("plan log after resume = %+v", log.Items)
	}
	// Nothing new: a quiet tick logs nothing for the job.
	if r := e.run("tick", "--quiet"); r.code != 0 || strings.Contains(r.stderr, "job ") {
		t.Fatalf("idle tick: %d %s", r.code, r.stderr)
	}
}

func TestJobDoesNotResumeAnApplyOfAnEarlierDefinition(t *testing.T) {
	e := newCLI(t)
	e.login()
	e.seedLibrary()
	e.seedMesa()
	e.ok("sync")
	e.ok("playlist", "manage", "Sunday Slow")
	e.ok("job", "add", e.writePlan("mesa.json", mesaJob(nil)))
	e.ok("job", "enable", "mesa-into-sunday")
	e.fake.Queue("POST", "/v1/playlists/"+sundayID+"/items", fakespotify.Response{Status: 429,
		Body: `{"error": {"status": 429, "message": "QUOTA_EXCEEDED"}}`, Header: map[string]string{"Retry-After": "3600"}})
	if r := e.run("job", "run", "mesa-into-sunday"); r.code != exitRateLimit {
		t.Fatalf("quota stop: %d %s", r.code, r.stderr)
	}
	e.exec(`DELETE FROM sync_state WHERE key LIKE 'ratelimit.%'`)

	// The definition changes: the stopped apply is left alone and this
	// run's own plan goes out instead.
	e.ok("job", "add", e.writePlan("mesa.json", mesaJob(map[string]int{"max_added": 50})))
	e.ok("job", "enable", "mesa-into-sunday")
	var res job.Result
	e.jsonOK(&res, "job", "run", "mesa-into-sunday")
	if res.Outcome != job.Applied || res.Resumed != 0 || res.Added != 2 || len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "earlier definition") {
		t.Fatalf("run after a change = %+v", res)
	}
	var log store.List[store.PlanLogEntry]
	e.jsonOK(&log, "plan", "log", "--applies")
	if len(log.Items) != 2 || log.Items[0].Status != "ok" || log.Items[1].Status != "partial" {
		t.Fatalf("plan log = %+v", log.Items)
	}
	// It is not looked at again.
	e.jsonOK(&res, "job", "run", "mesa-into-sunday")
	if res.Outcome != job.Nothing || len(res.Warnings) != 0 {
		t.Fatalf("next run = %+v", res)
	}
}
