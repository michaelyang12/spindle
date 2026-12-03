package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/michaelyang12/spindle/internal/config"
	"github.com/michaelyang12/spindle/internal/fakespotify"
	"github.com/michaelyang12/spindle/internal/fsutil"
	"github.com/michaelyang12/spindle/internal/schedule"
	"github.com/michaelyang12/spindle/internal/spotify"
	"github.com/michaelyang12/spindle/internal/store"
	"github.com/michaelyang12/spindle/internal/syncer"
)

type cliEnv struct {
	t         *testing.T
	fake      *fakespotify.Server
	paths     config.Paths
	goos      string
	home      string
	launchctl func(args ...string) ([]byte, error)
	exe       string
	stdin     string
	docs      Docs
	// sleeps records the Spotify client's waits, which return at once.
	sleeps []time.Duration
}

type result struct {
	stdout, stderr string
	code           int
}

func newCLI(t *testing.T) *cliEnv {
	t.Helper()
	fake := fakespotify.New()
	t.Cleanup(fake.Close)
	dir := t.TempDir()
	t.Setenv("SPINDLE_CLIENT_ID", "")
	t.Setenv("SPINDLE_REDIRECT_PORT", "")
	return &cliEnv{t: t, fake: fake, paths: config.Paths{ConfigDir: filepath.Join(dir, "config"), DataDir: filepath.Join(dir, "data")},
		goos: "darwin", home: filepath.Join(dir, "home"), exe: "/opt/homebrew/Cellar/spindle/1.0.0/bin/spindle",
		launchctl: func(args ...string) ([]byte, error) { return nil, errors.New("launchctl not faked") }}
}

func (e *cliEnv) app(out, errb *bytes.Buffer) *app {
	return &app{
		paths:           e.paths,
		stdin:           strings.NewReader(e.stdin),
		stdout:          out,
		stderr:          errb,
		spotifyAPI:      e.fake.APIURL(),
		spotifyAccounts: e.fake.AccountsURL(),
		spotifySleep: func(_ context.Context, d time.Duration) error {
			e.sleeps = append(e.sleeps, d)
			return nil
		},
		openBrowser: followRedirect,
		docs:        e.docs,
		goos:        e.goos,
		executable:  func() (string, error) { return e.exe, nil },
		newLaunchd: func() (*schedule.Launchd, error) {
			return &schedule.Launchd{Home: e.home, UID: 501, Run: e.launchctl, Sleep: func(time.Duration) {}}, nil
		},
	}
}

func (e *cliEnv) run(args ...string) result {
	e.t.Helper()
	var out, errb bytes.Buffer
	code := e.app(&out, &errb).run(context.Background(), args)
	r := result{out.String(), errb.String(), code}
	if code != 0 && jsonFlag(args, false) {
		e.checkErrorDoc(args, r)
	}
	return r
}

func (e *cliEnv) ok(args ...string) string {
	e.t.Helper()
	r := e.run(args...)
	if r.code != 0 {
		e.t.Fatalf("spindle %s: exit %d\nstdout: %s\nstderr: %s", strings.Join(args, " "), r.code, r.stdout, r.stderr)
	}
	return r.stdout
}

func (e *cliEnv) fail(args ...string) result {
	e.t.Helper()
	r := e.run(args...)
	if r.code == 0 {
		e.t.Fatalf("spindle %s succeeded, wanted failure\nstdout: %s", strings.Join(args, " "), r.stdout)
	}
	return r
}

func (e *cliEnv) jsonOK(v any, args ...string) {
	e.t.Helper()
	out := e.ok(append(args, "--json")...)
	if err := json.Unmarshal([]byte(out), v); err != nil {
		e.t.Fatalf("spindle %s --json: %v\n%s", strings.Join(args, " "), err, out)
	}
}

// login writes a valid token directly, skipping the browser flow.
func (e *cliEnv) login() {
	e.t.Helper()
	e.ok("config", "set", "client_id", "test-client")
	tok := &spotify.Token{AccessToken: "access-0", RefreshToken: "refresh-0", Scope: strings.Join(spotify.Scopes, " "), ExpiresAt: time.Now().Add(time.Hour)}
	if err := spotify.SaveToken(e.paths.TokenFile(), tok); err != nil {
		e.t.Fatal(err)
	}
}

func (e *cliEnv) seedLibrary() {
	f := e.fake
	f.Lock()
	defer f.Unlock()
	f.SavedTracks = []fakespotify.Saved{
		{ID: fakespotify.TrackKerala, AddedAt: "2026-11-20T10:00:00Z"},
		{ID: fakespotify.TrackTexasSun, AddedAt: "2026-11-19T10:00:00Z"},
		{ID: fakespotify.TrackMaria, AddedAt: "2026-11-18T10:00:00Z"},
		{ID: fakespotify.TrackFriday, AddedAt: "2026-11-17T10:00:00Z"},
	}
	f.SavedAlbums = []fakespotify.Saved{{ID: fakespotify.AlbumMigration, AddedAt: "2026-10-01T00:00:00Z"}}
	f.Followed = []string{fakespotify.ArtistKhruangbin}
	f.Playlists = []*fakespotify.Playlist{
		{ID: "6aWdjOr3Bf3yLeNhHnXmV1", Name: "Sunday Slow", OwnerID: fakespotify.MeID, Snapshot: "snapA", Items: []fakespotify.Item{
			{URI: spotify.TrackURI(fakespotify.TrackMaria), AddedAt: "2026-10-01T00:00:00Z", AddedBy: fakespotify.MeID},
			{URI: spotify.TrackURI(fakespotify.TrackKerala), AddedAt: "2026-10-02T00:00:00Z", AddedBy: fakespotify.MeID},
			{URI: fakespotify.EpisodeURI, AddedAt: "2026-10-03T00:00:00Z", AddedBy: fakespotify.MeID},
		}},
		{ID: "37i9dQZF1DXcBWIGoYBM5M", Name: "Today's Top Hits", OwnerID: "spotify", Snapshot: "x"},
	}
	now := time.Now()
	f.Plays = []fakespotify.Play{
		{TrackID: fakespotify.TrackMaria, PlayedAt: now.Add(-1 * time.Hour), ContextURI: "spotify:playlist:6aWdjOr3Bf3yLeNhHnXmV1"},
		{TrackID: fakespotify.TrackMaria, PlayedAt: now.Add(-2 * time.Hour)},
		{TrackID: fakespotify.TrackBreak, PlayedAt: now.Add(-3 * time.Hour)},
	}
	f.Top["artists/medium_term"] = []string{fakespotify.ArtistKhruangbin, fakespotify.ArtistBonobo}
	f.Top["tracks/medium_term"] = []string{fakespotify.TrackMaria, fakespotify.TrackKerala}
	f.Top["artists/short_term"] = []string{fakespotify.ArtistBonobo}
}

// followRedirect plays the browser: it "approves" the consent page by
// calling the redirect URI with a code and the same state.
func followRedirect(authURL string) error {
	u, err := url.Parse(authURL)
	if err != nil {
		return err
	}
	q := u.Query()
	go func() {
		resp, err := http.Get(q.Get("redirect_uri") + "?code=ok&state=" + url.QueryEscape(q.Get("state")))
		if err == nil {
			resp.Body.Close()
		}
	}()
	return nil
}

func freePort(t *testing.T) int {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

func TestErrorsNameTheFix(t *testing.T) {
	e := newCLI(t)
	r := e.fail("sync")
	if !strings.Contains(r.stderr, "fix: spindle config set client_id") || r.code != exitAuth {
		t.Fatalf("no client id: %d %s", r.code, r.stderr)
	}
	e.ok("config", "set", "client_id", "c")
	r = e.fail("sync")
	if !strings.Contains(r.stderr, "not logged in") || !strings.Contains(r.stderr, "fix: spindle auth login") || r.code != exitAuth {
		t.Fatalf("not logged in: %s", r.stderr)
	}
	r = e.fail("show", "track", "kerala")
	if !strings.Contains(r.stderr, "fix: spindle sync") || r.code != exitNotFound {
		t.Fatalf("no db: %s", r.stderr)
	}
	r, ej := e.failJSON("sync", "--only", "bogus")
	if fixArgv(ej) != "spindle sync --help" || ej.Code != "usage" || r.code != exitUsage || !strings.Contains(ej.Message, "bogus") {
		t.Fatalf("json error = %q", r.stderr)
	}
}

func TestJSONErrorsBeforeFlagParsing(t *testing.T) {
	e := newCLI(t)
	for _, args := range [][]string{{"bogus", "--json"}, {"sync", "--bogus", "--json"}} {
		if r := e.fail(args...); r.code != exitUsage {
			t.Errorf("%v: %q", args, r.stderr)
		}
	}
}

// TestJSONErrorsEverySpelling: every bool spelling pflag accepts turns
// --json on (or off) for every error, wherever it sits among the args.
func TestJSONErrorsEverySpelling(t *testing.T) {
	e := newCLI(t)
	for _, spelling := range []string{"--json", "--json=true", "--json=1", "--json=t", "--json=T", "--json=TRUE", "--json=True"} {
		for _, args := range [][]string{
			{"find", spelling, "foo", "--limit", "x"},
			{"find", "foo", "--limit", "x", spelling},
			{spelling, "find", "foo"},
			{"bogus", spelling},
		} {
			if r := e.fail(args...); r.code != exitUsage || !json.Valid([]byte(r.stderr)) {
				t.Errorf("%v: exit %d, stderr not JSON: %q", args, r.code, r.stderr)
			}
		}
	}
	for _, spelling := range []string{"--json=false", "--json=0", "--json=f", "--json=F", "--json=FALSE", "--json=False"} {
		for _, args := range [][]string{
			{"find", "--json", spelling, "foo", "--limit", "x"},
			{"find", "foo", "--limit", "x", "--json", spelling},
		} {
			r := e.fail(args...)
			if r.code != exitUsage || !strings.HasPrefix(r.stderr, "error:") {
				t.Errorf("%v: exit %d, want a text error: %q", args, r.code, r.stderr)
			}
		}
	}
}

func TestJSONFlagPrescan(t *testing.T) {
	cases := []struct {
		args []string
		want bool
	}{
		{nil, false},
		{[]string{"find", "--json"}, true},
		{[]string{"find", "--json=1"}, true},
		{[]string{"find", "--json=True"}, true},
		{[]string{"find", "--json", "--json=0"}, false},
		{[]string{"find", "--json=f", "--json"}, true},
		{[]string{"find", "--json=maybe"}, false},
		{[]string{"find", "--", "--json"}, false},
		{[]string{"find", "--jsonx"}, false},
	}
	for _, c := range cases {
		if got := jsonFlag(c.args, false); got != c.want {
			t.Errorf("jsonFlag(%q) = %v, want %v", c.args, got, c.want)
		}
	}
}

func TestUsageErrorsNameHelp(t *testing.T) {
	e := newCLI(t)
	cases := map[string][]string{
		"spindle show track --help": {"show", "track"},
		"spindle sql --help":        {"sql", "SELECT 1", "--bogus"},
		"spindle sync --help":       {"sync", "extra"},
		"spindle show --help":       {"show", "bogus"},
		"spindle --help":            {"bogus"},
		"spindle auth --help":       {"auth", "nope"},
	}
	for fix, args := range cases {
		r := e.fail(args...)
		if r.code != exitUsage || !strings.Contains(r.stderr, "fix: "+fix) {
			t.Errorf("%v: exit %d\n%s", args, r.code, r.stderr)
		}
	}
	if out := e.ok("show"); !strings.Contains(out, "Usage:") {
		t.Errorf("bare group should print help:\n%s", out)
	}
}

func TestSyncShow(t *testing.T) {
	e := newCLI(t)
	e.login()
	e.seedLibrary()

	var res struct {
		Steps []struct {
			Step   string         `json:"step"`
			Counts map[string]int `json:"counts"`
			Error  string         `json:"error"`
		} `json:"steps"`
	}
	e.jsonOK(&res, "sync")
	if len(res.Steps) != 4 || res.Steps[0].Step != "plays" || res.Steps[1].Counts["tracks"] != 4 || res.Steps[2].Counts["playlists"] != 1 {
		t.Fatalf("sync = %+v", res)
	}
}

func TestSyncLockPreventsOverlap(t *testing.T) {
	e := newCLI(t)
	e.login()
	old := lockWait
	lockWait = 0
	t.Cleanup(func() { lockWait = old })
	unlock, err := fsutil.Lock(context.Background(), e.paths.SyncLock(), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	r := e.fail("sync")
	if !strings.Contains(r.stderr, "another spindle sync is running") {
		t.Fatalf("stderr = %s", r.stderr)
	}
}

// rateLimit429 is a 429 without a quota reason: a rate limit, which covers
// every request.
const rateLimit429 = `{"error": {"status": 429, "message": "API rate limit exceeded"}}`

func TestRateLimitIsRespectedUntilForced(t *testing.T) {
	e := newCLI(t)
	e.login()
	e.seedLibrary()
	e.fake.Queue("GET", "/v1/me/tracks", fakespotify.Response{Status: 429, Body: rateLimit429, Header: map[string]string{"Retry-After": "7200"}})
	r := e.fail("sync")
	if r.code != exitRateLimit || !strings.Contains(r.stderr, "rate limited") {
		t.Fatalf("first sync: %d %s", r.code, r.stderr)
	}
	before := len(e.fake.RequestLog())
	r = e.fail("sync")
	if r.code != exitRateLimit || !strings.Contains(r.stderr, "fix: spindle sync --force") {
		t.Fatalf("second sync: %d %s", r.code, r.stderr)
	}
	if len(e.fake.RequestLog()) != before {
		t.Fatal("sync called Spotify during the back-off")
	}
	e.ok("sync", "--force")
}

// A quota error pauses only its bucket: later syncs skip that step, run the
// rest and succeed; plan check, which reads playlists, is not blocked by a
// library quota.
func TestQuotaPausesOnlyItsBucket(t *testing.T) {
	e := newCLI(t)
	e.login()
	e.seedLibrary()
	e.fake.Queue("GET", "/v1/me/tracks", fakespotify.Response{Status: 429, Body: string(fakespotify.Fixture("error_429_quota.json")), Header: map[string]string{"Retry-After": "7200"}})
	if r := e.fail("sync"); r.code != exitRateLimit || !strings.Contains(r.stderr, "quota exceeded (library)") {
		t.Fatalf("first sync: %d %s", r.code, r.stderr)
	}
	before := e.fake.CountRequests("GET /v1/me/tracks")
	var res struct {
		Steps []syncer.StepResult `json:"steps"`
	}
	// A plain sync skips the library and succeeds; naming it fails with 75.
	e.jsonOK(&res, "sync")
	if e.fake.CountRequests("GET /v1/me/tracks") != before || !strings.Contains(res.Steps[1].Skipped, "not calling Spotify") || res.Steps[0].Skipped != "" {
		t.Fatalf("second sync: %+v", res.Steps)
	}
	if r := e.fail("sync", "--only", "library"); r.code != exitRateLimit || !strings.Contains(r.stderr, "fix: spindle sync --only library --force") {
		t.Fatalf("sync --only library: %d %s", r.code, r.stderr)
	}
	var st syncer.Status
	e.jsonOK(&st, "sync", "status")
	if len(st.Backoffs) != 1 || st.Backoffs[0].Bucket != "library" {
		t.Fatalf("status backoffs = %+v", st.Backoffs)
	}
	if text := e.ok("sync", "status"); !strings.Contains(text, "library until") {
		t.Fatalf("status text:\n%s", text)
	}
	e.ok("playlist", "manage", sundayID)
	p := e.writePlan("p.json", map[string]any{"ops": []map[string]any{{"op": "rename", "playlist": sundayID, "name": "Sunday Slower"}}})
	e.ok("plan", "check", p)
	// A plan that deletes needs the library bucket too.
	d := e.writePlan("d.json", map[string]any{"ops": []map[string]any{{"op": "delete", "playlist": sundayID}}})
	e.ok("plan", "check", d)
	if r := e.fail("plan", "apply", d); r.code != exitRateLimit || !strings.Contains(r.stderr, "not calling Spotify") {
		t.Fatalf("apply of a delete during a library quota: %d %s", r.code, r.stderr)
	}
}

func TestForbiddenPointsAtAccountSetup(t *testing.T) {
	e := newCLI(t)
	e.login()
	e.fake.Queue("GET", "/v1/me/tracks", fakespotify.Response{Status: 403, Body: string(fakespotify.Fixture("error_403_playlist.json"))})
	r := e.fail("sync", "--only", "library")
	if r.code != exitAuth || !strings.Contains(r.stderr, "fix: spindle auth status") || !strings.Contains(r.stderr, "User Management") {
		t.Fatalf("403: %d %s", r.code, r.stderr)
	}
}

func TestJSONIsCompact(t *testing.T) {
	e := newCLI(t)
	out := e.ok("config", "--json")
	if strings.Count(out, "\n") != 1 {
		t.Fatalf("json spans lines:\n%s", out)
	}
}

func TestListeningCommands(t *testing.T) {
	e := newCLI(t)
	e.login()
	e.seedLibrary()
	e.ok("sync")

	out := e.ok("show", "track", fakespotify.TrackMaria)
	if !strings.Contains(out, "plays") || !strings.Contains(out, "2, last") || !strings.Contains(out, "affinity") {
		t.Fatalf("show track:\n%s", out)
	}

	out = e.ok("find", "maria")
	if !strings.Contains(out, "track") || !strings.Contains(out, fakespotify.TrackMaria) || !strings.Contains(out, "none: 1 candidate") {
		t.Fatalf("find maria:\n%s", out)
	}
	var found matchDoc
	e.docOK("find", &found, "find", "khruangbin", "--type", "artist")
	if found.Status != "unique" || found.Candidates.Total != 1 || found.Top.Entity.Type != "artist" {
		t.Fatalf("find artist = %+v", found)
	}
	e.docOK("find", &found, "find", "Khruangbin - Texas Sun", "--type", "track")
	if top := found.Top; top == nil || len(top.Entity.Artists) != 2 || top.Entity.Artists[1].Name != "Leon Bridges" ||
		top.Entity.Album == nil || top.Entity.Album.Name != "Texas Sun" || top.MatchType != "exact" {
		t.Fatalf("find track credits = %+v", found)
	}
	out = e.ok("find", "texas", "sun")
	if !strings.Contains(out, "ARTIST") || !strings.Contains(out, "ALBUM") || !strings.Contains(out, "Khruangbin, Leon Bridges") || !strings.Contains(out, "ambiguous:") {
		t.Fatalf("find table:\n%s", out)
	}
	e.docOK("find", &found, "find", "sunday slow")
	if found.Status != "unique" || found.Top.Entity.Type != "playlist" {
		t.Fatalf("find playlist = %+v", found)
	}
	e.docOK("find", &found, "find", "khruangbin", "--limit", "2", "--offset", "1")
	if len(found.Candidates.Items) != 2 || found.Candidates.Items[0].Rank != 2 || found.Candidates.NextOffset == nil || *found.Candidates.NextOffset != 3 {
		t.Fatalf("find page = %+v", found.Candidates)
	}
	if r := e.fail("find", "x", "--offset", "-1"); r.code != exitUsage {
		t.Fatalf("negative offset: %s", r.stderr)
	}
	if r, ej := e.failJSON("find", "spotify:episode:"+fakespotify.TrackMaria); r.code != exitUsage || ej.Code != "kind_mismatch" {
		t.Fatalf("episode URI: %s", r.stderr)
	}
	if r := e.fail("find", "x", "--type", "podcast"); r.code != exitUsage {
		t.Fatalf("bad type: %s", r.stderr)
	}
	r := e.fail("show", "track", "no such song")
	if !strings.Contains(r.stderr, "fix: spindle find 'no such song'") {
		t.Fatalf("not found fix: %s", r.stderr)
	}

	out = e.ok("schema", "track_affinity")
	if !strings.Contains(out, "track_affinity.score = 3*saved") {
		t.Fatalf("schema affinity note:\n%s", out)
	}
}

func TestSyncStatusAndBackup(t *testing.T) {
	e := newCLI(t)
	r := e.fail("sync", "status")
	if !strings.Contains(r.stderr, "fix: spindle sync") {
		t.Fatalf("status before sync: %s", r.stderr)
	}
	e.login()
	e.seedLibrary()
	e.ok("sync", "--backup")
	var st struct {
		Steps []struct {
			Step    string `json:"step"`
			OKAt    string `json:"ok_at"`
			LastRun *struct {
				Counts map[string]int `json:"counts"`
			} `json:"last_run"`
		} `json:"steps"`
		Backups  []string `json:"backups"`
		Schedule any      `json:"schedule"`
		User     string   `json:"user"`
	}
	e.jsonOK(&st, "sync", "status")
	if len(st.Steps) != 4 || st.Steps[0].Step != "plays" || st.Steps[0].OKAt == "" || st.Steps[0].LastRun.Counts["plays_added"] != 3 {
		t.Fatalf("status = %+v", st)
	}
	if len(st.Backups) != 1 || st.User != "Spindle Tester" {
		t.Fatalf("status = %+v", st)
	}
	fi, err := os.Stat(st.Backups[0])
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("backup file: %v %v", fi, err)
	}
	e.ok("sync", "--backup", "--only", "plays")
	e.jsonOK(&st, "sync", "status")
	if len(st.Backups) != 1 {
		t.Fatalf("second backup the same day: %v", st.Backups)
	}
	out := e.ok("sync", "status")
	for _, want := range []string{"STEP", "library", "ok", "3 plays", "1 followed artist", "last backup", "schedule", "not installed"} {
		if !strings.Contains(out, want) {
			t.Errorf("sync status missing %q:\n%s", want, out)
		}
	}
}

func (e *cliEnv) exec(query string, args ...any) {
	e.t.Helper()
	db, err := store.Open(e.paths.DBFile())
	if err != nil {
		e.t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(query, args...); err != nil {
		e.t.Fatal(err)
	}
}

func TestSyncLockAndQuietLog(t *testing.T) {
	e := newCLI(t)
	e.login()
	e.seedLibrary()
	e.ok("sync")
	old := lockWait
	lockWait = 0
	t.Cleanup(func() { lockWait = old })
	unlock, err := fsutil.Lock(context.Background(), e.paths.SyncLock(), 0)
	if err != nil {
		t.Fatal(err)
	}
	var st struct {
		Running bool `json:"sync_running"`
	}
	e.jsonOK(&st, "sync", "status")
	if !st.Running {
		t.Fatal("sync_running not reported while the lock is held")
	}
	if r := e.fail("sync"); r.code != exitRateLimit || !strings.Contains(r.stderr, "another spindle sync is running") {
		t.Fatalf("locked sync: %d %s", r.code, r.stderr)
	}
	r := e.run("sync", "--quiet")
	if r.code != 0 || !strings.Contains(r.stderr, "skipped: another spindle sync is running") {
		t.Fatalf("locked quiet sync: %d %s", r.code, r.stderr)
	}
	unlock()

	e.fake.Queue("GET", "/v1/me/tracks", fakespotify.Response{Status: 429, Body: string(fakespotify.Fixture("error_429.json")), Header: map[string]string{"Retry-After": "600"}})
	r = e.run("sync", "--quiet", "--full")
	if r.code != exitRateLimit || r.stdout != "" {
		t.Fatalf("quiet rate limit: %d %q %q", r.code, r.stdout, r.stderr)
	}
	lines := strings.Split(strings.TrimSpace(r.stderr), "\n")
	if n := strings.Count(r.stderr, "error:"); n != 1 {
		t.Fatalf("error printed %d times:\n%s", n, r.stderr)
	}
	if _, err := time.Parse(time.RFC3339, strings.Fields(lines[0])[0]); err != nil {
		t.Fatalf("log line without a timestamp: %q", lines[0])
	}
	if n := e.fake.CountRequests("GET /v1/me/player/recently-played"); n != 2 {
		t.Fatalf("plays not synced before the rate-limited step: %d requests", n)
	}
	r = e.run("sync", "--quiet")
	if r.code != exitRateLimit || !strings.Contains(r.stderr, "not calling Spotify until") {
		t.Fatalf("back-off: %s", r.stderr)
	}
	if _, err := time.Parse(time.RFC3339, strings.Fields(r.stderr)[0]); err != nil {
		t.Fatalf("back-off line without a timestamp: %q", r.stderr)
	}

	e.ok("auth", "logout")
	r = e.fail("sync", "--backup", "--force")
	if r.code != exitAuth {
		t.Fatalf("sync without login: %s", r.stderr)
	}
	if b, _ := store.Backups(e.paths.BackupDir()); len(b) != 1 {
		t.Fatalf("no backup without a login: %v", b)
	}
}

func TestRotateLog(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sync.log")
	os.WriteFile(path, make([]byte, 20), 0o600)
	rotateLog(path, 100)
	if _, err := os.Stat(path); err != nil {
		t.Fatal("small log rotated")
	}
	rotateLog(path, 10)
	if _, err := os.Stat(path + ".1"); err != nil {
		t.Fatal("large log not rotated")
	}
}

func TestFindAndNotFoundFixes(t *testing.T) {
	e := newCLI(t)
	e.login()
	e.seedLibrary()
	e.ok("sync")
	var res matchDoc
	e.docOK("find", &res, "find", "maria", "--type", "track,Tracks,artist,track")
	if res.Candidates.Total != 1 || len(res.Candidates.Items) != 1 {
		t.Fatalf("repeated types = %+v", res)
	}
	e.docOK("find", &res, "find", "khruangbin", "-", "maria")
	if res.Candidates.Total == 0 {
		t.Fatal("a lone dash stopped find from matching")
	}
	r := e.fail("show", "track", "Khruangbin - Nope")
	if !strings.Contains(r.stderr, "fix: spindle find 'Khruangbin Nope'") {
		t.Fatalf("name not found: %s", r.stderr)
	}
	r = e.fail("show", "track", "spotify:track:0000000000000000000000")
	if r.code != exitNotFound || !strings.Contains(r.stderr, "fix: spindle sync\n") || !strings.Contains(r.stderr, "not stored locally") {
		t.Fatalf("id not found: %s", r.stderr)
	}
}

func TestResolve(t *testing.T) {
	e := newCLI(t)
	e.login()
	e.seedLibrary()
	e.ok("sync")
	out := e.ok("resolve", "Khruangbin - Maria También", "Bonobo - Kerala (Live)")
	if !strings.Contains(out, "spotify:track:"+fakespotify.TrackMaria) || !strings.Contains(out, "unique") || !strings.Contains(out, "library") {
		t.Fatalf("resolve:\n%s", out)
	}
	var rs resolveDoc
	e.docOK("resolve", &rs, "resolve", "Leon Bridges - Coming Home", "Nobody - Nothing At All")
	if rs.Outcome != "complete" || rs.Counts.Query != 2 || rs.Counts.Unique != 1 || rs.Counts.None != 1 {
		t.Fatalf("resolve counts = %+v", rs)
	}
	top := rs.Results[0].Match.Top
	if rs.Results[0].Status != "unique" || top == nil || top.Source != "spotify" || top.MatchType != "exact" || rs.Results[1].Status != "none" {
		t.Fatalf("resolve json = %+v", rs)
	}
	if b := top.Entity; len(b.Artists) != 1 || b.Artists[0].ID != fakespotify.ArtistLeon || b.Artists[0].Name != "Leon Bridges" ||
		b.Album == nil || b.Album.Name != "Coming Home" || b.Album.ID == "" {
		t.Fatalf("spotify match credits = %+v", b)
	}
	e.docOK("resolve", &rs, "resolve", "Khruangbin - Texas Sun")
	if b := rs.Results[0].Match.Top; b == nil || b.Source != "library" || len(b.Entity.Artists) != 2 || b.Entity.Artists[1].Name != "Leon Bridges" || b.Entity.Album.Name != "Texas Sun" {
		t.Fatalf("library match credits = %+v", rs.Results[0].Match.Top)
	}
	if out := e.ok("resolve", "Khruangbin - Texas Sun"); !strings.Contains(out, "Khruangbin, Leon Bridges - Texas Sun") {
		t.Fatalf("resolve table:\n%s", out)
	}
	// Kerala (Live) and the unknown track each try both queries; Coming Home
	// needs one; Maria and Texas Sun are in the library and need none.
	if n := e.fake.CountRequests("GET /v1/search"); n != 5 {
		t.Fatalf("search requests = %d (library hits must not search)", n)
	}
	// A track URI the library lacks is none without a search; a URI of
	// another type is refused before any search.
	e.docOK("resolve", &rs, "resolve", "spotify:track:0000000000000000000000")
	if rs.Results[0].Status != "none" || e.fake.CountRequests("GET /v1/search") != 5 {
		t.Fatalf("unknown URI = %+v", rs)
	}
	r, ej := e.failJSON("resolve", "Bonobo - Kerala", "spotify:album:"+fakespotify.AlbumPromises)
	if r.code != exitUsage || ej.Code != "kind_mismatch" || len(ej.Problems) != 1 || *ej.Problems[0].Location.Arg != 1 {
		t.Fatalf("album URI: %d %s", r.code, r.stderr)
	}
	// --limit and --offset page each result's candidates.
	e.docOK("resolve", &rs, "resolve", "Khruangbin", "--limit", "1", "--offset", "1")
	if c := rs.Results[0].Match.Candidates; len(c.Items) != 1 || c.Items[0].Rank != 2 || c.Total < 3 {
		t.Fatalf("paged candidates = %+v", c)
	}
}

func TestResolveReadsStdin(t *testing.T) {
	e := newCLI(t)
	e.login()
	e.seedLibrary()
	e.ok("sync")
	e.stdin = "\"Khruangbin - Maria También\"\n\n  {\"artists\": [\"Leon Bridges\"], \"title\": \"Coming Home\", \"why\": \"soul opener\"}  \n"
	var rs resolveDoc
	e.docOK("resolve", &rs, "resolve", "-", "Bonobo - Kerala")
	if rs.Counts.Query != 3 || rs.Counts.Unique != 3 || rs.Results[0].Why != nil || *rs.Results[1].Why != "soul opener" {
		t.Fatalf("resolve stdin = %+v", rs)
	}
	// A structured line is matched as its one reading.
	if in := rs.Results[1].Match.Query.Interpretations; len(in) != 1 || in[0].Artists[0] != "Leon Bridges" || in[0].Title != "Coming Home" {
		t.Fatalf("interpretations = %+v", in)
	}
	for i, want := range []any{1, 3, nil} {
		got := rs.Results[i]
		if got.Index != i || (want == nil) != (got.Line == nil) || (got.Line != nil && *got.Line != want) {
			t.Errorf("result %d: index %d line %v, want line %v", i, got.Index, got.Line, want)
		}
	}
	if rs.Results[1].Match.Query.Raw != "Leon Bridges - Coming Home" {
		t.Fatalf("query = %q", rs.Results[1].Match.Query.Raw)
	}
	e.stdin = "\n"
	if r := e.fail("resolve", "-"); r.code != exitUsage || !strings.Contains(r.stderr, "no queries") {
		t.Fatalf("empty stdin: %d %s", r.code, r.stderr)
	}
	e.stdin = "Bonobo - Kerala\n{\"title\": \"x\"}\n{\"query\": \" \", \"why\": 1}\n"
	_, ej := e.failJSON("resolve", "-")
	got := []string{}
	for _, p := range ej.Problems {
		got = append(got, string(p.Code)+"@"+locationText(p.Location))
	}
	if want := []string{"json_syntax@stdin line 1, column 1", "missing_field@stdin line 2", "invalid_value@stdin line 3 (/query)",
		"invalid_type@stdin line 3 (/why)"}; !slices.Equal(got, want) {
		t.Fatalf("bad resolve lines = %v", got)
	}
}

// resolve searches at most 50 queries a run; the rest are deferred with
// run_cap, retryable at once.
func TestResolveRunCap(t *testing.T) {
	e := newCLI(t)
	e.login()
	e.seedLibrary()
	e.ok("sync")
	var lines []string
	for i := range 51 {
		lines = append(lines, `"Nobody - Song `+strconv.Itoa(i)+`"`)
	}
	e.stdin = "\"Bonobo - Kerala\"\n" + strings.Join(lines, "\n")
	r, ej := e.failJSON("resolve", "-")
	var rs resolveDoc
	if r.code != exitRateLimit || ej.Code != "run_cap" || ej.Retry == nil || !partialOf(ej, "resolve", &rs) {
		t.Fatalf("run cap: %d %s", r.code, r.stderr)
	}
	last := rs.Results[51]
	if rs.Outcome != "partial" || rs.Counts.Unique != 1 || rs.Counts.None != 50 || rs.Counts.Deferred != 1 ||
		last.Status != "deferred" || *last.DeferredReason != "run_cap" || last.Retry == nil || last.Retry.Source != "heuristic" {
		t.Fatalf("run cap results = %+v", rs.Counts)
	}
}

// Without a login, the library still answers; queries that need a search
// are deferred with auth_required, and the run exits 4.
func TestResolveWithoutLogin(t *testing.T) {
	e := newCLI(t)
	e.login()
	e.seedLibrary()
	e.ok("sync")
	e.ok("auth", "logout")
	var rs resolveDoc
	e.docOK("resolve", &rs, "resolve", "Bonobo - Kerala")
	r, ej := e.failJSON("resolve", "Bonobo - Kerala", "Tycho - Awake")
	if r.code != exitAuth || ej.Code != "auth_required" || !partialOf(ej, "resolve", &rs) {
		t.Fatalf("logged out: %d %s", r.code, r.stderr)
	}
	if d := rs.Results[1]; d.Status != "deferred" || *d.DeferredReason != "auth_required" || d.Retry != nil || rs.Results[0].Status != "unique" {
		t.Fatalf("logged-out results = %+v", rs.Results)
	}
}

func TestFindPunctuationOnly(t *testing.T) {
	e := newCLI(t)
	e.login()
	e.seedLibrary()
	e.ok("sync")
	var res matchDoc
	e.docOK("find", &res, "find", "!!!")
	if res.Candidates.Total != 0 {
		t.Fatalf("punctuation-only query matched %d items", res.Candidates.Total)
	}
	e.exec(`INSERT INTO artists (id, name) VALUES ('0Bang00000000000000000', '!!!')`)
	e.docOK("find", &res, "find", "!!!")
	if res.Status != "unique" || res.Top.Entity.Name != "!!!" {
		t.Fatalf("the band !!! = %+v", res)
	}
}

func TestQuietErrorsStampEveryLine(t *testing.T) {
	e := newCLI(t)
	e.login()
	e.seedLibrary()
	e.ok("sync")
	e.fake.Queue("GET", "/v1/me/tracks", fakespotify.Response{Status: 429, Body: string(fakespotify.Fixture("error_429.json")), Header: map[string]string{"Retry-After": "600"}})
	r := e.run("sync", "--quiet", "--full")
	for _, l := range strings.Split(strings.TrimSpace(r.stderr), "\n") {
		if _, err := time.Parse(time.RFC3339, strings.Fields(l)[0]); err != nil {
			t.Fatalf("unstamped line %q in:\n%s", l, r.stderr)
		}
	}
}

func TestSyncAndResolveDuringBackoff(t *testing.T) {
	e := newCLI(t)
	e.login()
	e.seedLibrary()
	e.ok("sync")
	// A rate-limit back-off stops every Spotify call.
	e.fake.Queue("GET", "/v1/me/player/recently-played", fakespotify.Response{Status: 429, Body: rateLimit429, Header: map[string]string{"Retry-After": "7200"}})
	if r := e.fail("sync"); r.code != exitRateLimit {
		t.Fatalf("quota: %d %s", r.code, r.stderr)
	}
	before := len(e.fake.RequestLog())
	r, ej := e.failJSON("sync")
	if r.code != exitRateLimit || ej.Code != "backed_off" || ej.Retry == nil || len(e.fake.RequestLog()) != before {
		t.Fatalf("sync during back-off: %d %s %s", r.code, r.stdout, r.stderr)
	}

	// resolve respects the back-off too, but still answers from the library.
	r, ej = e.failJSON("resolve", "Khruangbin - Maria También", "Leon Bridges - Coming Home")
	var rs resolveDoc
	if r.code != exitRateLimit || ej.Code != "backed_off" || !strings.Contains(r.stderr, `"spindle","resolve","Khruangbin - Maria También","Leon Bridges - Coming Home","--json","--force"`) ||
		len(e.fake.RequestLog()) != before || !partialOf(ej, "resolve", &rs) {
		t.Fatalf("resolve during back-off: %d %s %s", r.code, r.stdout, r.stderr)
	}
	if d := rs.Results[1]; rs.Results[0].Status != "unique" || d.Status != "deferred" || *d.DeferredReason != "backed_off" ||
		d.Retry == nil || d.Retry.Source != "recorded" || d.Match.Status != "none" {
		t.Fatalf("results during back-off = %+v", rs.Results)
	}
	// When the library answers every query, nothing waited: exit 0.
	e.docOK("resolve", &rs, "resolve", "Khruangbin - Maria También")
	if rs.Outcome != "complete" || len(e.fake.RequestLog()) != before {
		t.Fatalf("library-only resolve during back-off = %+v", rs)
	}
}

func TestSyncWithoutSpotifyLoginStillBacksUp(t *testing.T) {
	e := newCLI(t)
	e.login()
	e.seedLibrary()
	e.ok("sync", "--only", "library")
	e.ok("auth", "logout")
	var res struct {
		Steps  []syncer.StepResult `json:"steps"`
		Backup struct {
			Made bool `json:"made"`
		} `json:"backup"`
	}
	// The scheduled job keeps backing up while the login has expired.
	r, ej := e.failJSON("sync", "--quiet", "--backup")
	if r.code != exitAuth || !partialOf(ej, "sync", &res) || len(res.Steps) != 0 || !res.Backup.Made {
		t.Fatalf("logged-out sync: %d %s %s", r.code, r.stdout, r.stderr)
	}
}

func TestResolveKeepsResultsOnRateLimit(t *testing.T) {
	e := newCLI(t)
	e.login()
	e.seedLibrary()
	e.ok("sync")
	e.fake.Queue("GET", "/v1/search", fakespotify.Response{Status: 429, Body: string(fakespotify.Fixture("error_429_quota.json")), Header: map[string]string{"Retry-After": "7200"}})
	r, ej := e.failJSON("resolve", "Khruangbin - Maria También", "Leon Bridges - Coming Home", "Tycho - Awake")
	var out resolveDoc
	if r.code != exitRateLimit || ej.Code != "quota_exceeded" || ej.Retry == nil || *ej.Retry.Bucket != "catalog" || !partialOf(ej, "resolve", &out) {
		t.Fatalf("resolve: %d %q %s", r.code, r.stdout, r.stderr)
	}
	if out.Counts.Unique != 1 || out.Counts.Deferred != 2 || *out.Results[1].DeferredReason != "quota_exceeded" ||
		*out.Results[2].DeferredReason != "quota_exceeded" || out.Results[2].Retry == nil {
		t.Fatalf("partial results = %+v", out)
	}
	if n := e.fake.CountRequests("GET /v1/search"); n != 1 {
		t.Fatalf("searched %d times after the quota", n)
	}
	if r := e.fail("resolve", "Leon Bridges - Coming Home"); r.code != exitRateLimit || !strings.Contains(r.stderr, "not calling Spotify") {
		t.Fatalf("back-off not recorded: %d %s", r.code, r.stderr)
	}
}

// A search Spotify answers ends the back-offs it shows to be over, as in
// sync: after a catalog quota or a rate limit, resolve --force unblocks plain
// resolve. A quota on another bucket stays.
func TestResolveAnswerEndsBackoff(t *testing.T) {
	e := newCLI(t)
	e.login()
	e.seedLibrary()
	e.ok("sync")
	const query = "Leon Bridges - Coming Home"
	for _, body := range []string{string(fakespotify.Fixture("error_429_quota.json")), rateLimit429} {
		e.fake.Queue("GET", "/v1/search", fakespotify.Response{Status: 429, Body: body, Header: map[string]string{"Retry-After": "7200"}})
		if r := e.fail("resolve", query); r.code != exitRateLimit {
			t.Fatalf("429: %d %s", r.code, r.stderr)
		}
		if r := e.fail("resolve", query); r.code != exitRateLimit || !strings.Contains(r.stderr, "not calling Spotify") {
			t.Fatalf("back-off not recorded: %d %s", r.code, r.stderr)
		}
		e.ok("resolve", "--force", query)
		before := e.fake.CountRequests("GET /v1/search")
		e.ok("resolve", query)
		if e.fake.CountRequests("GET /v1/search") == before {
			t.Fatalf("resolve still backed off after a forced search was answered (%s)", body)
		}
	}
	e.fake.Queue("GET", "/v1/me/tracks", fakespotify.Response{Status: 429, Body: string(fakespotify.Fixture("error_429_quota.json")), Header: map[string]string{"Retry-After": "7200"}})
	if r := e.fail("sync", "--only", "library"); r.code != exitRateLimit {
		t.Fatalf("library quota: %d %s", r.code, r.stderr)
	}
	e.ok("resolve", query)
	var st syncer.Status
	e.jsonOK(&st, "sync", "status")
	if len(st.Backoffs) != 1 || st.Backoffs[0].Bucket != spotify.BucketLibrary {
		t.Fatalf("a search ended another bucket's back-off: %+v", st.Backoffs)
	}
}

// TestFixCommandsExist checks that every fix written in the source starts
// with a real command (and subcommand, for command groups).
func TestFixCommandsExist(t *testing.T) {
	root := (&app{}).rootCmd()
	files, err := filepath.Glob("../*/*.go")
	if err != nil {
		t.Fatal(err)
	}
	lit := regexp.MustCompile(`"spindle ([a-z][a-z-]*)(?: ([a-z][a-z-]*))?`)
	checked := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for n, line := range strings.Split(string(data), "\n") {
			if !strings.Contains(strings.ToLower(line), "fix") {
				continue
			}
			for _, m := range lit.FindAllStringSubmatch(line, -1) {
				cmd, rest, err := root.Find([]string{m[1]})
				if err != nil || cmd == root || len(rest) > 0 {
					t.Errorf("%s:%d: no command %q", f, n+1, m[1])
					continue
				}
				if cmd.HasSubCommands() && m[2] != "" {
					if sub, _, err := cmd.Find([]string{m[2]}); err != nil || sub == cmd {
						t.Errorf("%s:%d: no command %q %q", f, n+1, m[1], m[2])
					}
				}
				checked++
			}
		}
	}
	if checked < 30 {
		t.Fatalf("only %d fix commands found; is the pattern stale?", checked)
	}
}

func TestFlagsGoAfterTheCommand(t *testing.T) {
	e := newCLI(t)
	for _, args := range [][]string{{"--json", "plan", "apply", "my plan.json"}, {"plan", "--json", "apply", "my plan.json"}} {
		r := e.run(args...)
		if r.code != exitUsage || !strings.Contains(r.stderr, "put flags after the command: spindle plan apply") ||
			!strings.Contains(r.stderr, `"argv":["spindle","plan","apply","--json","my plan.json"]`) {
			t.Fatalf("%v: %d %s", args, r.code, r.stderr)
		}
	}
	if r := e.run("--version"); r.code != 0 {
		t.Fatalf("--version: %d %s", r.code, r.stderr)
	}
}
