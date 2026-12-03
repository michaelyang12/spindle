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

	"go.yaml.in/yaml/v3"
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

func TestConfigSetShowUnset(t *testing.T) {
	e := newCLI(t)
	e.ok("config", "set", "client_id", "abc123")
	out := e.ok("config")
	if !strings.Contains(out, "abc123") || strings.Contains(out, "lastfm") {
		t.Fatalf("config output:\n%s", out)
	}
	var view configView
	e.jsonOK(&view, "config")
	if view.Keys[0].Key != "client_id" || view.Keys[0].Source != "file" || view.Keys[1].Value != "8765" {
		t.Fatalf("view = %+v", view)
	}
	t.Setenv("SPINDLE_CLIENT_ID", "fromenv")
	e.jsonOK(&view, "config")
	if view.Keys[0].Value != "fromenv" || !strings.HasPrefix(view.Keys[0].Source, "env") {
		t.Fatalf("env override not shown: %+v", view.Keys[0])
	}
	r := e.fail("config", "set", "nope", "x")
	if !strings.Contains(r.stderr, "unknown config key") || !strings.Contains(r.stderr, "fix: spindle config set --help") || r.code != exitUsage {
		t.Fatalf("stderr = %s", r.stderr)
	}
	r = e.fail("config", "set", "redirect_port", "http")
	if !strings.Contains(r.stderr, "port number") {
		t.Fatalf("stderr = %s", r.stderr)
	}
	if r := e.fail("config", "set", "lastfm_api_key", "x"); r.code != exitUsage {
		t.Fatalf("removed key accepted: %d %s", r.code, r.stderr)
	}
	e.ok("config", "set", "redirect_port", "9000")
	e.ok("config", "unset", "redirect_port")
	cfg, _ := config.LoadFile(e.paths)
	if cfg.RedirectPort != 0 {
		t.Fatal("unset did not remove key")
	}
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

func TestAuthLoginStatusLogout(t *testing.T) {
	e := newCLI(t)
	e.ok("config", "set", "client_id", "test-client")
	port := freePort(t)
	r := e.run("auth", "login", "--port", strconv.Itoa(port))
	if r.code != 0 {
		t.Fatalf("login failed: %s", r.stderr)
	}
	if !strings.Contains(r.stdout, "Spindle Tester (spindletester)") || !strings.Contains(r.stderr, "127.0.0.1:"+strconv.Itoa(port)+"/callback") {
		t.Fatalf("login output:\n%s\n%s", r.stdout, r.stderr)
	}
	tok, err := spotify.LoadToken(e.paths.TokenFile())
	if err != nil || tok.AccessToken != "access-login" {
		t.Fatalf("token = %+v, %v", tok, err)
	}
	var st authStatus
	e.jsonOK(&st, "auth", "status")
	if st.UserID != fakespotify.MeID || len(st.MissingScopes) != 0 {
		t.Fatalf("status = %+v", st)
	}
	if out := e.ok("auth", "logout", "--json"); strings.TrimSpace(out) != `{"removed":true}` {
		t.Fatalf("logout json = %s", out)
	}
	r = e.fail("auth", "status")
	if !strings.Contains(r.stderr, "fix: spindle auth login") {
		t.Fatalf("status after logout: %s", r.stderr)
	}
}

func TestSyncShowSQLSchema(t *testing.T) {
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

	out := e.ok("show", "track", "Bonobo - Kerala")
	for _, want := range []string{"Kerala", fakespotify.TrackKerala, "Bonobo", "Migration", "4:10", "2026-11-20T10:00:00Z", "Sunday Slow (#2)"} {
		if !strings.Contains(out, want) {
			t.Errorf("show track missing %q:\n%s", want, out)
		}
	}

	var ar struct {
		Name     string   `json:"name"`
		Followed bool     `json:"followed"`
		Genres   []string `json:"genres"`
	}
	e.jsonOK(&ar, "show", "artist", "khruangbin")
	if ar.Name != "Khruangbin" || !ar.Followed || len(ar.Genres) == 0 {
		t.Fatalf("artist = %+v", ar)
	}

	out = e.ok("show", "playlist", "Sunday Slow", "--limit", "2")
	if !strings.Contains(out, "Maria") || strings.Contains(out, "Crate") || !strings.Contains(out, "2 of 3 shown") {
		t.Fatalf("show playlist:\n%s", out)
	}
	out = e.ok("show", "playlist", "sunday slow", "--limit", "0")
	if !strings.Contains(out, "Crate Digging, Episode 12") || !strings.Contains(out, fakespotify.EpisodeURI) {
		t.Fatalf("episode name or URI missing:\n%s", out)
	}
	var pl struct {
		Tracks struct {
			Items []struct {
				URI         string `json:"uri"`
				ArtistNames string `json:"artist_names"`
			} `json:"items"`
			Total int    `json:"total"`
			Shown int    `json:"shown"`
			Hint  string `json:"hint"`
		} `json:"tracks"`
	}
	e.jsonOK(&pl, "show", "playlist", "SUNDAY SLOW", "--limit", "1")
	if pl.Tracks.Total != 3 || pl.Tracks.Shown != 1 || pl.Tracks.Hint == "" || pl.Tracks.Items[0].ArtistNames != "Khruangbin" {
		t.Fatalf("playlist json = %+v", pl)
	}
	r := e.fail("show", "playlist", "Today's Top Hits")
	if !strings.Contains(r.stderr, "no playlist") {
		t.Fatalf("followed playlist should not be stored: %s", r.stderr)
	}

	r = e.fail("show", "track", "Khruangbin - ")
	if !strings.Contains(r.stderr, fakespotify.TrackMaria) || !strings.Contains(r.stderr, "fix: spindle show track <one of the candidate URIs>") || r.code != exitNotFound {
		t.Fatalf("ambiguous: %s", r.stderr)
	}

	out = e.ok("sql", "SELECT name FROM tracks ORDER BY name", "--limit", "2")
	if !strings.Contains(out, "Friday Morning") || strings.Contains(out, "Texas Sun") {
		t.Fatalf("sql:\n%s", out)
	}
	if !strings.Contains(out, "2 of 5 shown") || !strings.Contains(out, "Add WHERE or LIMIT") {
		t.Fatalf("sql footer missing:\n%s", out)
	}
	var q struct {
		Columns []string         `json:"columns"`
		Items   []map[string]any `json:"items"`
		Total   int              `json:"total"`
	}
	var counted struct{ Total, Shown int }
	for query, shown := range map[string]int{
		"WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 50) SELECT i FROM n":                   20,
		"WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 50) SELECT i FROM n LIMIT 30;":         30,
		"WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 50) SELECT i FROM n limit 30 offset 5": 30,
		"WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 50) SELECT i FROM n -- LIMIT 5":        20,
		"WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 50) SELECT i FROM n LIMIT 30 -- top":   30,
	} {
		e.jsonOK(&counted, "sql", query)
		if counted.Shown != shown {
			t.Fatalf("%s: shown %d, want %d", query, counted.Shown, shown)
		}
	}
	if e.jsonOK(&counted, "sql", "SELECT 1 UNION ALL SELECT 2 UNION ALL SELECT 3 LIMIT 3", "--limit", "2"); counted.Shown != 2 {
		t.Fatalf("--limit with LIMIT: %+v", counted)
	}
	e.jsonOK(&q, "sql", "SELECT count(*) AS n, 'x' AS s FROM saved_tracks")
	if len(q.Columns) != 2 || q.Columns[0] != "n" || q.Items[0]["n"].(float64) != 4 {
		t.Fatalf("sql json = %+v", q)
	}
	for _, q := range []string{
		"DELETE FROM saved_tracks",
		"VACUUM INTO '" + filepath.Join(t.TempDir(), "copy.db") + "'",
		"ATTACH '" + filepath.Join(t.TempDir(), "x.db") + "' AS x",
		"SELECT 1; DELETE FROM saved_tracks",
		"/* hi */ PRAGMA writable_schema = 1",
	} {
		r = e.fail("sql", q)
		if r.code != exitUsage {
			t.Errorf("%q not rejected up front: %d %s", q, r.code, r.stderr)
		}
	}
	e.ok("sql", "SELECT ';' AS semi; -- trailing comment")
	r = e.fail("sql", "WITH x AS (SELECT 1) DELETE FROM saved_tracks")
	if !strings.Contains(r.stderr, "readonly") && !strings.Contains(r.stderr, "read-only") {
		t.Fatalf("write not rejected: %s", r.stderr)
	}
	var dup struct {
		Columns []string         `json:"columns"`
		Items   []map[string]any `json:"items"`
	}
	e.jsonOK(&dup, "sql", "SELECT 1 AS name, 2 AS name, 3 AS name_2")
	if strings.Join(dup.Columns, ",") != "name,name_3,name_2" || dup.Items[0]["name_3"].(float64) != 2 || dup.Items[0]["name_2"].(float64) != 3 {
		t.Fatalf("duplicate columns = %+v", dup)
	}
	if n := e.ok("sql", "SELECT count(*) FROM saved_tracks"); !strings.Contains(n, "4") {
		t.Fatalf("rows deleted? %s", n)
	}

	out = e.ok("schema")
	for _, want := range []string{"saved_tracks (table)", "playlist_current (view)", "track_id TEXT (pk, -> tracks.id)"} {
		if !strings.Contains(out, want) {
			t.Errorf("schema missing %q", want)
		}
	}
	out = e.ok("schema", "playlist_items")
	if !strings.Contains(out, "CREATE TABLE playlist_items") {
		t.Fatalf("schema table sql:\n%s", out)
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

func TestLoginKeepsTokenWhenAccountCheckFails(t *testing.T) {
	e := newCLI(t)
	e.ok("config", "set", "client_id", "test-client")
	e.fake.Queue("GET", "/v1/me", fakespotify.Response{Status: 403, Body: string(fakespotify.Fixture("error_403_playlist.json"))})
	r := e.run("auth", "login", "--port", strconv.Itoa(freePort(t)))
	if r.code != 0 || !strings.Contains(r.stderr, "warning: logged in") {
		t.Fatalf("login: %d %s", r.code, r.stderr)
	}
	if _, err := spotify.LoadToken(e.paths.TokenFile()); err != nil {
		t.Fatal("token not saved")
	}
}

func TestJSONIsCompact(t *testing.T) {
	e := newCLI(t)
	out := e.ok("config", "--json")
	if strings.Count(out, "\n") != 1 {
		t.Fatalf("json spans lines:\n%s", out)
	}
}

func TestCheckReadOnlyQuery(t *testing.T) {
	ok := []string{"SELECT 1", " select 1 ;", "(SELECT 1)", "WITH a AS (SELECT 1) SELECT * FROM a", "VALUES (1)", "EXPLAIN SELECT 1", "SELECT 'a;b'", "SELECT 1 -- ; trailing"}
	for _, q := range ok {
		if err := checkReadOnlyQuery(q); err != nil {
			t.Errorf("%q rejected: %v", q, err)
		}
	}
	bad := []string{"", ";", "SELECT 1; SELECT 2", "PRAGMA foo", "ATTACH 'x' AS y", "VACUUM", "SELECT 'unterminated", "/* x", "INSERT INTO t VALUES (1)"}
	for _, q := range bad {
		if err := checkReadOnlyQuery(q); err == nil {
			t.Errorf("%q accepted", q)
		}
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

	out = e.ok("top", "artists")
	if !strings.Contains(out, "Top artists, last ~6 months") || !strings.Contains(out, "Khruangbin") || !strings.Contains(out, fakespotify.ArtistKhruangbin) {
		t.Fatalf("top artists:\n%s", out)
	}
	var top struct {
		Range string `json:"range"`
		Items []struct {
			Rank int    `json:"rank"`
			Name string `json:"name"`
		} `json:"items"`
		Total int `json:"total"`
	}
	e.jsonOK(&top, "top", "tracks", "--range", "medium", "--limit", "1")
	if top.Range != "medium_term" || top.Total != 2 || len(top.Items) != 1 || top.Items[0].Name != "Maria También" {
		t.Fatalf("top tracks = %+v", top)
	}
	var empty struct {
		Note       string `json:"note"`
		CapturedAt string `json:"captured_at"`
		Total      int    `json:"total"`
	}
	e.jsonOK(&empty, "top", "tracks", "--range", "long")
	if empty.Total != 0 || empty.CapturedAt == "" || !strings.Contains(empty.Note, "Spotify returned no top tracks") {
		t.Fatalf("empty range = %+v", empty)
	}
	if out := e.ok("top", "tracks", "--range", "long"); !strings.Contains(out, "Spotify returned no top tracks for the last ~year") {
		t.Fatalf("empty range table:\n%s", out)
	}
	e.exec(`DELETE FROM top_captures WHERE kind = 'track' AND range = 'long_term'`)
	r := e.fail("top", "tracks", "--range", "long")
	if r.code != exitNotFound || !strings.Contains(r.stderr, "fix: spindle sync --only top --full") {
		t.Fatalf("top never captured: %s", r.stderr)
	}
	r = e.fail("top", "artists", "--range", "decade")
	if r.code != exitUsage {
		t.Fatalf("bad range: %d %s", r.code, r.stderr)
	}
	out = e.ok("top", "tags")
	if !strings.Contains(out, "TAG") {
		t.Fatalf("top tags:\n%s", out)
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
	r = e.fail("show", "track", "no such song")
	if !strings.Contains(r.stderr, "fix: spindle find 'no such song'") {
		t.Fatalf("not found fix: %s", r.stderr)
	}

	out = e.ok("profile")
	for _, want := range []string{"# Taste profile", "4 liked songs", "3 plays recorded", "## Top artists, last ~6 months", "1. Khruangbin",
		"## On repeat", "## Highest affinity tracks", "## Decades"} {
		if !strings.Contains(out, want) {
			t.Errorf("profile missing %q:\n%s", want, out)
		}
	}
	var prof struct {
		Plays int      `json:"plays"`
		Gaps  []string `json:"gaps"`
	}
	e.jsonOK(&prof, "profile")
	if prof.Plays != 3 || prof.Gaps == nil {
		t.Fatalf("profile json = %+v", prof)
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

func TestScheduleInstallStatusUninstall(t *testing.T) {
	e := newCLI(t)
	loaded := false
	var calls []string
	e.launchctl = func(args ...string) ([]byte, error) {
		calls = append(calls, strings.Join(args, " "))
		switch args[0] {
		case "bootstrap":
			loaded = true
		case "bootout":
			loaded = false
		case "print":
			if !loaded {
				return nil, errors.New("exit status 113")
			}
			return []byte("state = not running\nruns = 1\nlast exit code = 1\nrun interval = 3600 seconds\n"), nil
		}
		return nil, nil
	}
	r := e.fail("schedule", "install")
	if r.code != exitAuth || !strings.Contains(r.stderr, "fix: spindle config set client_id") {
		t.Fatalf("install without config: %s", r.stderr)
	}
	e.ok("config", "set", "client_id", "c")
	r = e.fail("schedule", "install")
	if !strings.Contains(r.stderr, "fix: spindle auth login") {
		t.Fatalf("install without login: %s", r.stderr)
	}
	e.login()
	brew := filepath.Join(e.home, "brew")
	os.MkdirAll(filepath.Join(brew, "bin"), 0o755)
	os.WriteFile(filepath.Join(brew, "bin", "spindle"), nil, 0o755)
	out := e.ok("schedule", "install", "--program", filepath.Join(brew, "bin", "spindle"), "--every", "2h")
	if !strings.Contains(out, "sync --quiet --backup") || !strings.Contains(out, "2h0m0s") {
		t.Fatalf("install:\n%s", out)
	}
	plist, err := os.ReadFile(filepath.Join(e.home, "Library", "LaunchAgents", schedule.Label+".plist"))
	if err != nil || !strings.Contains(string(plist), "<integer>7200</integer>") || !strings.Contains(string(plist), e.paths.LogFile()) {
		t.Fatalf("plist: %v\n%s", err, plist)
	}
	out = e.ok("schedule", "status")
	if !strings.Contains(out, "last exit code 1") || !strings.Contains(out, "The last run failed") {
		t.Fatalf("status:\n%s", out)
	}
	if r := e.fail("schedule", "install", "--every", "1m"); r.code != exitUsage {
		t.Fatalf("short interval: %s", r.stderr)
	}
	var un struct {
		Removed bool `json:"removed"`
	}
	e.jsonOK(&un, "schedule", "uninstall")
	if !un.Removed || loaded {
		t.Fatalf("uninstall: %+v loaded=%v", un, loaded)
	}
}

func TestScheduleNeedsMacOS(t *testing.T) {
	e := newCLI(t)
	e.goos = "linux"
	e.exe = writeExe(t, filepath.Join(e.home, "50%", "spindle"))
	t.Setenv("XDG_CONFIG_HOME", "") // a developer's own setting would join the cron line
	t.Setenv("XDG_DATA_HOME", "/data dir")
	r := e.fail("schedule", "install")
	want := `0 * * * * XDG_DATA_HOME='/data dir' '` + filepath.Join(e.home, `50\%`, "spindle") + `' sync --quiet --backup >> ` + e.paths.LogFile() + ` 2>&1`
	fix := `fix: (crontab -l 2>/dev/null | grep -vF ' sync --quiet --backup'; echo '0 * * * * XDG_DATA_HOME='\''/data dir'\'' '\''`
	if r.code != exitUnsupported || !strings.Contains(r.stderr, "only works on macOS") || !strings.Contains(r.stderr, want) || !strings.Contains(r.stderr, fix) {
		t.Fatalf("linux: %s", r.stderr)
	}
	var st struct {
		Supported bool   `json:"supported"`
		CronLine  string `json:"cron_line"`
	}
	e.jsonOK(&st, "schedule", "status")
	if st.Supported || st.CronLine != want {
		t.Fatalf("linux status = %+v", st)
	}
	r = e.fail("schedule", "uninstall")
	if r.code != exitUnsupported || !strings.Contains(r.stderr, "fix: crontab -l | grep -vF ' sync --quiet --backup' | crontab -") || strings.Contains(r.stderr, "echo") {
		t.Fatalf("linux uninstall: %s", r.stderr)
	}
	e.exe = writeExe(t, filepath.Join(e.home, "go-build1", "exe", "spindle"))
	if r := e.fail("schedule", "install"); r.code != exitUsage || !strings.Contains(r.stderr, "temporary build") {
		t.Fatalf("linux go run: %s", r.stderr)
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

func writeExe(t *testing.T, path string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestScheduleProgramResolution(t *testing.T) {
	e := newCLI(t)
	e.launchctl = func(args ...string) ([]byte, error) {
		if args[0] == "print" {
			return nil, errors.New("exit status 113")
		}
		return nil, nil
	}
	e.login()
	brew := filepath.Join(e.home, "brew")
	e.exe = writeExe(t, filepath.Join(brew, "Cellar", "spindle", "1.2.0", "bin", "spindle"))
	writeExe(t, filepath.Join(brew, "bin", "spindle"))
	cfg := filepath.Join(e.home, "xdg config")
	t.Setenv("XDG_CONFIG_HOME", cfg)
	t.Setenv("XDG_DATA_HOME", "")
	var res struct {
		Program string   `json:"program"`
		Args    []string `json:"args"`
	}
	e.jsonOK(&res, "schedule", "install")
	if res.Program != filepath.Join(brew, "bin", "spindle") || strings.Join(res.Args, " ") != "sync --quiet --backup" {
		t.Fatalf("install = %+v", res)
	}
	plist, _ := os.ReadFile(filepath.Join(e.home, "Library", "LaunchAgents", schedule.Label+".plist"))
	for _, want := range []string{"<string>" + filepath.Join(brew, "bin", "spindle") + "</string>", "<key>XDG_CONFIG_HOME</key>", "<string>" + cfg + "</string>"} {
		if !strings.Contains(string(plist), want) {
			t.Errorf("plist missing %q:\n%s", want, plist)
		}
	}
	if strings.Contains(string(plist), "XDG_DATA_HOME") {
		t.Errorf("unset XDG_DATA_HOME written to the plist:\n%s", plist)
	}

	e.exe = writeExe(t, filepath.Join(e.home, "tmp", "go-build123", "b001", "exe", "spindle"))
	r := e.fail("schedule", "install")
	if r.code != exitUsage || !strings.Contains(r.stderr, "temporary build") || !strings.Contains(r.stderr, "fix: spindle schedule install --program") {
		t.Fatalf("go run binary: %s", r.stderr)
	}
	r = e.fail("schedule", "install", "--program", "relative/spindle")
	if abs, _ := filepath.Abs("relative/spindle"); r.code != exitUsage || !strings.Contains(r.stderr, abs) {
		t.Fatalf("missing program: %s", r.stderr)
	}
	notExec := filepath.Join(e.home, "plain")
	os.WriteFile(notExec, nil, 0o644)
	if r := e.fail("schedule", "install", "--program", notExec); !strings.Contains(r.stderr, "not an executable file") {
		t.Fatalf("non-executable: %s", r.stderr)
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

func TestProfileSectionsAndGaps(t *testing.T) {
	e := newCLI(t)
	e.login()
	e.seedLibrary()
	e.ok("sync")
	var p struct {
		TopArtists map[string]struct {
			Items []struct {
				Name  string `json:"name"`
				Rank  int    `json:"rank"`
				Count int    `json:"count"`
			} `json:"items"`
			Total int `json:"total"`
		} `json:"top_artists"`
		RecentSaves struct {
			Items []struct {
				SavedAt string `json:"saved_at"`
				Detail  string `json:"detail"`
			} `json:"items"`
		} `json:"recent_saves"`
		Gaps []string `json:"gaps"`
	}
	e.jsonOK(&p, "profile", "--limit", "1")
	med := p.TopArtists["medium_term"]
	if med.Total != 2 || len(med.Items) != 1 || med.Items[0].Rank != 1 || med.Items[0].Count != 0 {
		t.Fatalf("top artists = %+v", med)
	}
	if len(p.RecentSaves.Items) != 1 || p.RecentSaves.Items[0].SavedAt == "" {
		t.Fatalf("recent saves = %+v", p.RecentSaves)
	}
	gaps := strings.Join(p.Gaps, "\n")
	if !strings.Contains(gaps, "Spotify has no top tracks for long_term yet") || strings.Contains(gaps, "no genres") {
		t.Fatalf("gaps = %v", p.Gaps)
	}
	out := e.ok("profile", "--limit", "1")
	if !strings.Contains(out, "## Top artists, last ~6 months (1 of 2)") || !strings.Contains(out, "## Top tracks, last ~6 months") {
		t.Fatalf("profile:\n%s", out)
	}
	if !regexp.MustCompile(`## Recently liked \(1 of 4\)\n\n- Bonobo - Kerala \(\d{4}-\d{2}-\d{2}\)`).MatchString(out) {
		t.Fatalf("recently liked line:\n%s", out)
	}
}

func TestTopTagsEnvelope(t *testing.T) {
	e := newCLI(t)
	e.login()
	e.seedLibrary()
	e.ok("sync", "--only", "library")
	r := e.fail("top", "tags", "--json")
	if r.code != exitNotFound || r.stdout != "" || !strings.Contains(r.stderr, `"code":"no_data_yet"`) || !strings.Contains(r.stderr, `"argv":["spindle","sync","--only","top","--full","--json"]`) {
		t.Fatalf("never captured: %d %q %s", r.code, r.stdout, r.stderr)
	}
	e.ok("sync", "--only", "top")
	var tags struct {
		Range      string `json:"range"`
		CapturedAt string `json:"captured_at"`
		Note       string `json:"note"`
		Items      []struct {
			Tag     string  `json:"tag"`
			Score   float64 `json:"score"`
			Artists int     `json:"artists"`
			Example string  `json:"example_artists"`
		} `json:"items"`
	}
	e.jsonOK(&tags, "top", "tags")
	if tags.Range != "medium_term" || tags.CapturedAt == "" || len(tags.Items) == 0 || tags.Note != "" {
		t.Fatalf("top tags = %+v", tags)
	}
	if top := tags.Items[0]; top.Score <= 0 || top.Artists == 0 || top.Example == "" {
		t.Fatalf("top tag = %+v", top)
	}
	e.exec(`UPDATE artists SET genres = '[]'`)
	e.jsonOK(&tags, "top", "tags")
	if len(tags.Items) != 0 || !strings.Contains(tags.Note, "no genre tags or Spotify genres") {
		t.Fatalf("no genres = %+v", tags)
	}
	if out := e.ok("top", "tags"); !strings.Contains(out, "Your top artists have no genre tags or Spotify genres") {
		t.Fatalf("no genres table:\n%s", out)
	}
}

func TestGenreTagViews(t *testing.T) {
	e := newCLI(t)
	e.login()
	e.seedLibrary()
	var res struct {
		Steps []struct {
			Step string `json:"step"`
		} `json:"steps"`
	}
	e.jsonOK(&res, "sync")
	if len(res.Steps) != 4 || res.Steps[3].Step != "top" {
		t.Fatalf("steps = %+v", res.Steps)
	}
	if r := e.fail("sync", "--only", "tags"); r.code != exitUsage {
		t.Fatalf("--only tags: %d %s", r.code, r.stderr)
	}
	e.exec(`UPDATE artists SET genres = '[]'`)
	e.stdin = `{"subject": "artist:` + fakespotify.ArtistKhruangbin + `", "add": ["funk", "soul"], "reason": "test"}`
	e.ok("tag", "apply")
	e.stdin = ""

	out := e.ok("show", "artist", "khruangbin")
	if !strings.Contains(out, "funk") || strings.Contains(out, "lastfm") {
		t.Fatalf("show artist:\n%s", out)
	}
	out = e.ok("top", "tags")
	if !strings.Contains(out, "funk") || !strings.Contains(out, "yours") {
		t.Fatalf("top tags:\n%s", out)
	}
	out = e.ok("profile")
	if !strings.Contains(out, "## Genres") || !strings.Contains(out, "funk") || strings.Contains(out, "Last.fm") {
		t.Fatalf("profile genres:\n%s", out)
	}
	for _, gone := range []string{"similar", "discover"} {
		if r := e.fail(gone, "x"); r.code != exitUsage {
			t.Errorf("%s still runs: %d %s", gone, r.code, r.stderr)
		}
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
	e.stdin = "Khruangbin - Maria También\n\n  Leon Bridges - Coming Home  \n"
	var rs resolveDoc
	e.docOK("resolve", &rs, "resolve", "-", "Bonobo - Kerala")
	if rs.Counts.Query != 3 || rs.Counts.Unique != 3 {
		t.Fatalf("resolve stdin = %+v", rs)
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
		lines = append(lines, "Nobody - Song "+strconv.Itoa(i))
	}
	e.stdin = "Bonobo - Kerala\n" + strings.Join(lines, "\n")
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

func TestProfileAndTopTagsEdgeData(t *testing.T) {
	e := newCLI(t)
	e.login()
	e.seedLibrary()
	e.ok("sync")
	e.exec(`UPDATE saved_tracks SET added_at = ''`)
	e.exec(`INSERT INTO playlists (id, name, owner_id, snapshot_id, public, collaborative, managed) SELECT 'empty00000000000000000', 'Empty', owner_id, 's', 0, 0, 0 FROM playlists LIMIT 1`)
	e.ok("profile")
	var p struct {
		Playlists struct {
			Items []struct {
				Name  string `json:"name"`
				Count *int   `json:"count"`
			} `json:"items"`
		} `json:"playlists_by_size"`
	}
	e.jsonOK(&p, "profile")
	for _, it := range p.Playlists.Items {
		if it.Name == "Empty" && (it.Count == nil || *it.Count != 0) {
			t.Fatalf("empty playlist count = %v", it.Count)
		}
	}
	e.exec(`INSERT INTO top_captures (kind, range, captured_at, size) VALUES ('artist', 'medium_term', '2099-01-01T00:00:00.000Z', 0)`)
	var tags struct {
		Note    string `json:"note"`
		Artists int    `json:"top_artists"`
	}
	e.jsonOK(&tags, "top", "tags")
	if tags.Artists != 0 || !strings.Contains(tags.Note, "Spotify returned no top artists") {
		t.Fatalf("empty capture = %+v", tags)
	}
}

func TestTagNoteVocabExport(t *testing.T) {
	e := newCLI(t)
	e.login()
	e.seedLibrary()
	e.ok("sync")
	maria := `track:Khruangbin - Maria También`

	out := e.ok("vocab", "ls", "--kind", "energy")
	if !regexp.MustCompile(`(?s)low.*mid.*high.*peak`).MatchString(out) {
		t.Fatalf("energy scale order:\n%s", out)
	}
	type change struct {
		Op             string            `json:"op"`
		JudgmentsAdded int               `json:"judgments_added"`
		Aliases        map[string]string `json:"aliases"`
		Total          int               `json:"total"`
		Shown          int               `json:"shown"`
		Items          []struct {
			Subject   store.Subject `json:"subject"`
			Added     []string      `json:"added"`
			Removed   []string      `json:"removed"`
			Unchanged []string      `json:"unchanged"`
			Replaced  []string      `json:"replaced"`
		} `json:"items"`
	}
	var ch change
	e.jsonOK(&ch, "tag", "add", maria, "warm", "mid", "dinner", "chill", "--reason", "unhurried groove")
	if ch.JudgmentsAdded != 4 || ch.Aliases["chill"] != "calm" || ch.Shown != 1 || ch.Items[0].Subject.ID != fakespotify.TrackMaria ||
		ch.Items[0].Subject.Name != "Khruangbin - Maria También" || ch.Items[0].Replaced == nil {
		t.Fatalf("tag add = %+v", ch)
	}
	e.jsonOK(&ch, "tag", "add", maria, "warm", "--reason", "again")
	if ch.JudgmentsAdded != 0 || len(ch.Items[0].Unchanged) != 1 {
		t.Fatalf("repeat add = %+v", ch)
	}
	e.jsonOK(&ch, "tag", "add", "https://open.spotify.com/intl-de/track/"+fakespotify.TrackMaria+"?si=abc", "high", "--reason", "the outro builds")
	if ch.JudgmentsAdded != 2 || len(ch.Items[0].Replaced) != 1 || ch.Items[0].Replaced[0] != "mid" {
		t.Fatalf("energy replace = %+v", ch)
	}
	e.jsonOK(&ch, "tag", "rm", "spotify:track:"+fakespotify.TrackMaria, "dinner", "party", "--reason", "not for dinner")
	if ch.JudgmentsAdded != 1 || ch.Items[0].Removed[0] != "dinner" || ch.Items[0].Unchanged[0] != "party" {
		t.Fatalf("tag rm = %+v", ch)
	}
	if out := e.ok("tag", "rm", maria, "party", "--reason", "x"); strings.Contains(out, "REPLACED") {
		t.Fatalf("rm table has a REPLACED column:\n%s", out)
	}
	var tr struct {
		Tags []struct {
			Tag    string `json:"tag"`
			Kind   string `json:"kind"`
			Reason string `json:"reason"`
		} `json:"tags"`
	}
	e.jsonOK(&tr, "show", "track", maria)
	got := []string{}
	for _, tg := range tr.Tags {
		got = append(got, tg.Tag+"/"+tg.Kind)
	}
	if strings.Join(got, " ") != "calm/mood warm/mood high/energy" {
		t.Fatalf("current tags = %v", got)
	}

	if r := e.fail("tag", "add", maria, "warm"); r.code != exitUsage || !strings.Contains(r.stderr, "--reason is required") {
		t.Fatalf("no reason: %s", r.stderr)
	}
	r, ej := e.failJSON("tag", "add", maria, "chil", "warmm", "--reason", "x")
	if r.code != exitNotFound || ej.Code != "unknown_tag" || fixArgv(ej) != "spindle vocab ls" || len(ej.Problems) != 2 ||
		firstTag(ej.Problems[0].Match) != "calm" || firstTag(ej.Problems[1].Match) != "warm" || !strings.Contains(r.stderr, `"spindle","vocab","add","chil"`) {
		t.Fatalf("unknown tags with suggestions: %s", r.stderr)
	}
	r = e.fail("tag", "add", maria, "qwxz", "--reason", "x")
	if !strings.Contains(r.stderr, "fix: spindle vocab add qwxz --kind <mood|energy|context|genre>") {
		t.Fatalf("unknown tag without suggestions: %s", r.stderr)
	}
	if r := e.fail("tag", "ls", "qwxz"); !strings.Contains(r.stderr, "fix: spindle vocab ls") {
		t.Fatalf("tag ls unknown tag: %s", r.stderr)
	}
	r = e.fail("tag", "add", maria, "low", "peak", "--reason", "x")
	if r.code != exitUsage || !strings.Contains(r.stderr, "one energy level") {
		t.Fatalf("two energy tags: %s", r.stderr)
	}
	if r := e.fail("tag", "add", "Khruangbin", "warm", "--reason", "x"); r.code != exitUsage || !strings.Contains(r.stderr, "is not a subject") {
		t.Fatalf("bare subject: %s", r.stderr)
	}
	if r := e.fail("tag", "add", maria, "warm", "artist:Bonobo", "--reason", "x"); r.code != exitUsage || !strings.Contains(r.stderr, "subjects come before the tags") {
		t.Fatalf("subject after tags: %s", r.stderr)
	}
	if r := e.fail("tag", "add", maria, "", "--reason", "x"); r.code != exitUsage || !strings.Contains(r.stderr, "tag is empty") {
		t.Fatalf("empty tag: %s", r.stderr)
	}
	if r := e.fail("tag", "add", "spotify:track:0000000000000000000000", "warm", "--reason", "x"); r.code != exitNotFound || !strings.Contains(r.stderr, "fix: spindle sync") {
		t.Fatalf("unknown id: %s", r.stderr)
	}
	if r := e.fail("tag", "add", "https://open.spotify.com/episode/0000000000000000000000", "warm", "--reason", "x"); r.code != exitUsage || !strings.Contains(r.stderr, "is a episode") {
		t.Fatalf("episode URL: %s", r.stderr)
	}
	if r := e.fail("tag", "add", "track:https://open.spotify.com/album/"+fakespotify.AlbumConTodo, "warm", "--reason", "x"); r.code != exitUsage || !strings.Contains(r.stderr, "is a album, not a track") {
		t.Fatalf("type mismatch: %s", r.stderr)
	}
	r = e.fail("tag", "add", "track:khruangbin", "warm", "--reason", "my reason")
	if r.code != exitNotFound || !strings.Contains(r.stderr, "fix: spindle tag add <one of the candidate URIs> warm --reason 'my reason'") ||
		strings.Count(r.stderr, fakespotify.TrackMaria) != 1 {
		t.Fatalf("ambiguous subject: %s", r.stderr)
	}

	// Several subjects, as arguments or from stdin (sql --raw output).
	e.jsonOK(&ch, "tag", "add", "artist:Khruangbin", "spotify:artist:"+fakespotify.ArtistBonobo, "artist:khruangbin", "funk", "--reason", "groove-led")
	if len(ch.Items) != 2 || ch.JudgmentsAdded != 2 {
		t.Fatalf("several subjects = %+v", ch)
	}
	e.stdin = e.ok("sql", "--raw", "SELECT 'track:' || track_id FROM saved_tracks ORDER BY added_at")
	if strings.Contains(e.stdin, "track_id") || len(strings.Split(strings.TrimSpace(e.stdin), "\n")) < 3 {
		t.Fatalf("sql --raw = %q", e.stdin)
	}
	e.jsonOK(&ch, "tag", "add", "-", "focus", "--reason", "steady")
	if ch.Total < 3 {
		t.Fatalf("stdin subjects = %+v", ch)
	}
	e.stdin = "artist:Khruangbin\n# comment\nartist:Nobody At All\nartist:Also Nobody\n"
	r = e.fail("tag", "add", "-", "warm", "--reason", "x")
	if r.code != exitNotFound || !strings.Contains(r.stderr, "stdin line 3") || !strings.Contains(r.stderr, "stdin line 4") || !strings.Contains(r.stderr, "nothing was recorded") {
		t.Fatalf("bad stdin lines: %s", r.stderr)
	}

	var ls struct {
		Items []struct {
			Type     string   `json:"type"`
			URI      string   `json:"uri"`
			Name     string   `json:"name"`
			Tags     []string `json:"tags"`
			Affinity *float64 `json:"affinity"`
		} `json:"items"`
		Total int `json:"total"`
	}
	e.jsonOK(&ls, "tag", "ls", "funk", "--type", "artist")
	if ls.Total != 2 || ls.Items[0].Name != "Bonobo" || ls.Items[0].URI != "spotify:artist:"+fakespotify.ArtistBonobo || ls.Items[0].Affinity != nil {
		t.Fatalf("tag ls = %+v", ls)
	}
	e.jsonOK(&ls, "tag", "ls", "warm", "high")
	if ls.Total != 1 || ls.Items[0].Type != "track" || strings.Join(ls.Items[0].Tags, ",") != "calm,warm,high,focus" || ls.Items[0].Affinity == nil {
		t.Fatalf("tag ls two tags = %+v", ls)
	}
	e.jsonOK(&ls, "tag", "ls", "focus", "--energy", "mid..peak", "--type", "track,album")
	if ls.Total != 1 {
		t.Fatalf("energy range = %+v", ls)
	}
	e.jsonOK(&ls, "tag", "ls", "focus", "--not", "warm", "--sort", "affinity")
	if ls.Total < 2 {
		t.Fatalf("--not = %+v", ls)
	}
	for _, it := range ls.Items {
		if slices.Contains(it.Tags, "warm") {
			t.Fatalf("--not kept a warm subject: %+v", ls)
		}
	}
	e.jsonOK(&ls, "tag", "ls", "--any", "funk", "--any", "dinner")
	if ls.Total != 2 {
		t.Fatalf("--any = %+v", ls)
	}
	if r := e.fail("tag", "ls", "--energy", "warm"); r.code != exitUsage {
		t.Fatalf("--energy with a mood: %s", r.stderr)
	}

	// Per-subject changes in one transaction.
	e.stdin = `{"subject": "artist:Tycho", "add": ["dreamy"], "reason": "x"}` + "\n"
	if r := e.fail("tag", "apply"); r.code != exitNotFound || !strings.Contains(r.stderr, "line 1:") {
		t.Fatalf("apply unknown subject: %s", r.stderr)
	}
	e.stdin = `{"subject": "artist:Bonobo", "add": ["dreamy", "low"], "remove": ["funk"], "reason": "hazy"}
{"subject": "track:Khruangbin - Maria También", "add": ["dremy"], "reason": "x"}
{"subject": "artist:Khruangbin", "add": ["warm"]}
not json
`
	r = e.fail("tag", "apply", "-")
	if !strings.Contains(r.stderr, "3 of 4 lines have problems") || !strings.Contains(r.stderr, "stdin line 2: not in the tag vocabulary: dremy\n      did you mean dreamy?") ||
		!strings.Contains(r.stderr, "stdin line 3: a reason is required") || !strings.Contains(r.stderr, "stdin line 4: not a JSON object") {
		t.Fatalf("apply problems: %s", r.stderr)
	}
	e.stdin = `{"subject": "artist:Bonobo", "add": ["dreamy", "low"], "remove": ["funk"], "reason": "hazy"}` + "\n" +
		`{"subject": "artist:Khruangbin", "add": ["warm", "late-night"], "reason": "evening"}` + "\n"
	e.jsonOK(&ch, "tag", "apply")
	if ch.Op != "apply" || ch.Total != 2 || strings.Join(ch.Items[0].Removed, ",") != "funk" || strings.Join(ch.Items[1].Added, ",") != "warm,late night" {
		t.Fatalf("apply = %+v", ch)
	}

	e.ok("note", "artist:Khruangbin", "Best as a late-night backdrop")
	out = e.ok("show", "artist", "khruangbin")
	if !strings.Contains(out, "funk (genre)") || !regexp.MustCompile(`note \d{4}-\d{2}-\d{2}: Best as a late-night backdrop`).MatchString(out) {
		t.Fatalf("show artist judgments:\n%s", out)
	}
	if r := e.fail("note", "artist:Khruangbin", "  "); r.code != exitUsage || !strings.Contains(r.stderr, "fix: spindle note --help") {
		t.Fatalf("empty note: %d %s", r.code, r.stderr)
	}
	e.stdin = "artist:Bonobo\nartist:Khruangbin\n"
	var noted struct {
		Items []struct {
			JudgmentID int64 `json:"judgment_id"`
		} `json:"items"`
	}
	e.jsonOK(&noted, "note", "-", "evening listening")
	if len(noted.Items) != 2 || noted.Items[0].JudgmentID == 0 {
		t.Fatalf("note stdin = %+v", noted)
	}
	if out := e.ok("profile", "--limit", "2"); !strings.Contains(out, "## Your notes (newest first) (2 of 3)") ||
		!strings.Contains(out, "- artist Khruangbin: evening listening (") || strings.Contains(out, "late-night backdrop") {
		t.Fatalf("profile notes:\n%s", out)
	}

	// show album takes subject syntax too.
	var al struct {
		ID   string `json:"id"`
		Tags []any  `json:"tags"`
	}
	e.jsonOK(&al, "show", "album", "album:"+fakespotify.AlbumConTodo)
	if al.ID != fakespotify.AlbumConTodo || al.Tags == nil {
		t.Fatalf("show album = %+v", al)
	}

	var added struct {
		Name string `json:"name"`
		Kind string `json:"kind"`
		Rank *int   `json:"rank"`
	}
	e.jsonOK(&added, "vocab", "add", "Bittersweet", "--kind", "mood", "--description", "happy and sad at once")
	if added.Name != "bittersweet" || added.Kind != "mood" || added.Rank != nil {
		t.Fatalf("vocab add = %+v", added)
	}
	if r := e.fail("vocab", "add", "bittersweet", "--kind", "mood"); r.code != exitConflict || !strings.Contains(r.stderr, "already a mood tag") {
		t.Fatalf("duplicate tag: %s", r.stderr)
	}
	if r := e.fail("vocab", "add", "simmering", "--kind", "energy"); r.code != exitUsage || !strings.Contains(r.stderr, "need --rank") {
		t.Fatalf("energy without rank: %s", r.stderr)
	}
	if r := e.fail("vocab", "add", "simmering", "--kind", "energy", "--rank", "20"); !strings.Contains(r.stderr, `taken by "mid"`) {
		t.Fatalf("rank taken: %s", r.stderr)
	}
	e.ok("vocab", "add", "simmering", "--kind", "energy", "--rank", "25")
	if r := e.fail("vocab", "add", "x", "--kind", "colour"); r.code != exitUsage {
		t.Fatalf("bad kind: %s", r.stderr)
	}
	for _, name := range []string{"track:abc", "rock, roll", "a;b"} {
		if r := e.fail("vocab", "add", name, "--kind", "genre"); r.code != exitUsage {
			t.Fatalf("bad name %q accepted: %s", name, r.stderr)
		}
	}
	e.ok("vocab", "alias", "Groovy", "funk")
	if r := e.fail("vocab", "alias", "calm", "warm"); !strings.Contains(r.stderr, "already a mood tag") {
		t.Fatalf("alias of a tag: %s", r.stderr)
	}
	if r := e.fail("vocab", "alias", "chill", "warm"); !strings.Contains(r.stderr, `already an alias of "calm"`) {
		t.Fatalf("alias reuse: %s", r.stderr)
	}
	if r := e.fail("vocab", "alias", "x", "nonexistent"); r.code != exitNotFound || !strings.Contains(r.stderr, `no tag "nonexistent"`) || strings.Contains(r.stderr, "vocab alias nonexistent") {
		t.Fatalf("alias to unknown: %s", r.stderr)
	}
	if r := e.fail("vocab", "add", "mellow", "--kind", "mood"); !strings.Contains(r.stderr, `already an alias of "calm"`) {
		t.Fatalf("tag named like an alias: %s", r.stderr)
	}
	e.ok("vocab", "unalias", "groovy")
	if r := e.fail("tag", "add", "artist:Bonobo", "groovy", "--reason", "x"); r.code != exitNotFound {
		t.Fatalf("removed alias still resolves: %s", r.stderr)
	}

	// Renaming re-tags subjects; the old name keeps resolving.
	var vc store.VocabChange
	e.jsonOK(&vc, "vocab", "rename", "late night", "after hours", "--reason", "clearer")
	if vc.Action != "renamed" || vc.Subjects != 1 {
		t.Fatalf("rename = %+v", vc)
	}
	e.jsonOK(&ch, "tag", "add", "artist:Bonobo", "late night", "--reason", "x")
	if ch.Aliases["late night"] != "after hours" || ch.Items[0].Added[0] != "after hours" {
		t.Fatalf("old name after rename = %+v", ch)
	}
	e.jsonOK(&vc, "vocab", "rename", "euphoric", "playful", "--reason", "too close")
	if vc.Action != "merged" {
		t.Fatalf("merge = %+v", vc)
	}
	if r := e.fail("vocab", "rename", "warm", "high", "--reason", "x"); r.code != exitConflict || !strings.Contains(r.stderr, "only tags of one kind merge") {
		t.Fatalf("cross-kind merge: %s", r.stderr)
	}
	e.jsonOK(&vc, "vocab", "rm", "simmering", "--reason", "unused")
	if vc.Action != "deleted" {
		t.Fatalf("rm unused = %+v", vc)
	}
	e.jsonOK(&vc, "vocab", "rm", "dreamy", "--reason", "too vague")
	if vc.Action != "retired" || vc.Subjects != 1 {
		t.Fatalf("rm used = %+v", vc)
	}
	if r := e.fail("tag", "add", "artist:Bonobo", "dreamy", "--reason", "x"); r.code != exitNotFound {
		t.Fatalf("retired tag still usable: %s", r.stderr)
	}
	var vocab struct {
		Items []struct {
			Name     string   `json:"name"`
			Aliases  []string `json:"aliases"`
			Replaces []string `json:"replaces"`
			Uses     int      `json:"uses"`
		} `json:"items"`
	}
	e.jsonOK(&vocab, "vocab", "ls")
	for _, v := range vocab.Items {
		switch v.Name {
		case "calm":
			if !slices.Contains(v.Aliases, "mellow") || v.Uses != 1 {
				t.Fatalf("calm = %+v", v)
			}
		case "after hours":
			if !slices.Contains(v.Replaces, "late night") || !slices.Contains(v.Aliases, "night") || v.Uses != 2 {
				t.Fatalf("after hours = %+v", v)
			}
		case "late night", "dreamy", "simmering", "euphoric":
			t.Fatalf("retired tag listed: %+v", v)
		}
	}

	var prof struct {
		Coverage store.TagCoverage `json:"tag_coverage"`
	}
	e.jsonOK(&prof, "profile")
	if prof.Coverage.Tagged == 0 || prof.Coverage.Energy != 1 || prof.Coverage.Subjects < 5 {
		t.Fatalf("tag coverage = %+v", prof.Coverage)
	}

	yml := e.ok("export")
	var exp store.Export
	if err := yaml.Unmarshal([]byte(yml), &exp); err != nil {
		t.Fatalf("export is not YAML: %v\n%s", err, yml)
	}
	if exp.Version != 1 || exp.Judgments[0].Subject.Name != "Khruangbin - Maria También" || exp.Judgments[0].Reason != "unhurried groove" {
		t.Fatalf("export = %d %+v", exp.Version, exp.Judgments[0])
	}
	retired := map[string]string{}
	for _, v := range exp.Vocab {
		if v.RetiredAt != "" {
			retired[v.Name] = v.ReplacedBy
		}
	}
	merged := false
	for _, v := range exp.Vocab {
		merged = merged || v.Name == "playful" && slices.Contains(v.Aliases, "euphoric")
	}
	if retired["late night"] != "after hours" || retired["dreamy"] != "" || len(retired) != 2 || !merged {
		t.Fatalf("retired tags in export = %v", retired)
	}
	path := filepath.Join(t.TempDir(), "judgments.json")
	var wrote struct {
		Path      string `json:"path"`
		Judgments int    `json:"judgments"`
	}
	e.jsonOK(&wrote, "export", "--output", path)
	data, err := os.ReadFile(path)
	if err != nil || wrote.Judgments != len(exp.Judgments) || !json.Valid(data) {
		t.Fatalf("export file: %+v %v", wrote, err)
	}
	ypath := filepath.Join(t.TempDir(), "judgments.yaml")
	e.ok("export", "-o", ypath, "--json")
	if data, err := os.ReadFile(ypath); err != nil || json.Valid(data) || yaml.Unmarshal(data, &exp) != nil {
		t.Fatalf("yaml export file: %v", err)
	}
	if r := e.fail("export", "-o", filepath.Join(t.TempDir(), "missing", "x.yaml")); !strings.Contains(r.stderr, "fix: spindle export --output") {
		t.Fatalf("bad export path: %s", r.stderr)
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

func TestVocabMaintenanceAndBatchErrors(t *testing.T) {
	e := newCLI(t)

	// The vocabulary can be maintained before the first sync.
	r := e.fail("vocab", "add", "chill", "--kind", "mood")
	if !strings.Contains(r.stderr, "fix: spindle vocab unalias chill") {
		t.Fatalf("alias clash fix: %s", r.stderr)
	}
	var vc store.VocabChange
	e.jsonOK(&vc, "vocab", "rename", "latin", "latin american", "--reason", "clearer")
	if vc.OldName != "alias" {
		t.Fatalf("unused rename = %+v", vc)
	}
	e.jsonOK(&vc, "vocab", "rm", "latin american", "--reason", "not needed")
	if vc.Action != "deleted" {
		t.Fatalf("rm after rename = %+v", vc)
	}
	e.ok("vocab", "add", "latin", "--kind", "genre")
	e.jsonOK(&vc, "vocab", "rename", "calm", "chill", "--reason", "the word people use")
	if vc.Action != "renamed" {
		t.Fatalf("rename to own alias = %+v", vc)
	}
	out := e.ok("vocab", "ls", "--kind", "mood")
	if !regexp.MustCompile(`chill\s+\d*\s*0\s+.*\bcalm\b`).MatchString(out) {
		t.Fatalf("swapped alias:\n%s", out)
	}
	if r := e.fail("sql", "--raw", "--json", "SELECT 1"); r.code != exitUsage {
		t.Fatalf("--raw --json: %s", r.stderr)
	}

	e.login()
	e.seedLibrary()
	e.ok("sync")
	if r := e.fail("tag", "add", "-", "-", "warm", "--reason", "x"); r.code != exitUsage || !strings.Contains(r.stderr, "may be given once") {
		t.Fatalf("stdin twice: %s", r.stderr)
	}
	r, ej := e.failJSON("tag", "add", "track:khruangbin", "album:Nothing Here", "artist:Bonobo", "warm", "--reason", "x")
	if len(ej.Problems) != 2 || *ej.Problems[0].Location.Arg != 0 || ej.Problems[0].Match == nil ||
		*ej.Problems[1].Location.Arg != 1 || ej.Code.ExitCode() != exitNotFound || r.code != exitNotFound {
		t.Fatalf("batch subject errors: %s", r.stderr)
	}
	e.stdin = `{"subject": "artist:Bonobo", "add": ["warm"], "reason": "x"} trailing` + "\n"
	if r := e.fail("tag", "apply"); !strings.Contains(r.stderr, "more than one JSON value") {
		t.Fatalf("trailing content: %s", r.stderr)
	}
	e.ok("note", "artist:Bonobo", "artist:Khruangbin", "evening listening")
	if r := e.fail("note", "artist:Bonobo", "evening", "listening"); r.code != exitUsage || !strings.Contains(r.stderr, "comes last") {
		t.Fatalf("unquoted note: %s", r.stderr)
	}
	e.ok("tag", "add", "artist:Bonobo", "high", "--reason", "x")
	e.ok("tag", "add", "artist:Khruangbin", "low", "--reason", "x")
	var ls struct {
		Total int `json:"total"`
	}
	e.jsonOK(&ls, "tag", "ls", "--any", "high,peak")
	if ls.Total != 1 {
		t.Fatalf("--any list = %+v", ls)
	}
	e.jsonOK(&ls, "tag", "ls", "--energy", "peak..low")
	if ls.Total != 2 {
		t.Fatalf("reversed range = %+v", ls)
	}
	var al struct {
		Tracks store.List[store.Ref] `json:"tracks"`
	}
	e.jsonOK(&al, "show", "album", "album:"+fakespotify.AlbumConTodo, "--limit", "1")
	if al.Tracks.Shown != 1 || al.Tracks.Total < 1 {
		t.Fatalf("show album tracks = %+v", al.Tracks)
	}
	var prof struct {
		Coverage store.TagCoverage `json:"tag_coverage"`
	}
	e.jsonOK(&prof, "profile")
	if prof.Coverage.ByType["artist"] != 2 || prof.Coverage.ByType["track"] != 0 {
		t.Fatalf("coverage by type = %+v", prof.Coverage)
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

func TestShowTakesASubject(t *testing.T) {
	e := newCLI(t)
	e.login()
	e.seedLibrary()
	e.ok("sync")
	for _, args := range [][]string{
		{"show", "track:" + fakespotify.TrackMaria},
		{"show", "--json", "spotify:track:" + fakespotify.TrackMaria},
		{"show", "https://open.spotify.com/track/" + fakespotify.TrackMaria, "--json"},
	} {
		if out := e.ok(args...); !strings.Contains(out, "Maria") {
			t.Fatalf("%v:\n%s", args, out)
		}
	}
	if out := e.ok("show", "playlist:"+sundayID, "--limit", "1"); !strings.Contains(out, "Sunday Slow") {
		t.Fatalf("show playlist subject with flags:\n%s", out)
	}
	if r := e.fail("show", "Bonobo"); r.code != exitUsage || !strings.Contains(r.stderr, "give a type") {
		t.Fatalf("show without a type: %d %s", r.code, r.stderr)
	}
	if r := e.fail("show", "track:"+fakespotify.TrackMaria, "--limit", "x"); r.code != exitUsage || !strings.Contains(r.stderr, "fix: spindle show track --help") {
		t.Fatalf("bad flag through a subject: %d %s", r.code, r.stderr)
	}
	if r := e.fail("show", "track:Khruangbin"); r.code != exitNotFound || !strings.Contains(r.stderr, "fix: spindle show <one of the candidate URIs>") {
		t.Fatalf("ambiguous subject: %d %s", r.code, r.stderr)
	}
	if r := e.fail("show", "track:"); r.code != exitUsage || !strings.Contains(r.stderr, `"track:" names no track`) {
		t.Fatalf("empty subject: %d %s", r.code, r.stderr)
	}
	if r := e.fail("show", fakespotify.EpisodeURI); r.code != exitUsage || !strings.Contains(r.stderr, "cannot show an episode") {
		t.Fatalf("episode: %d %s", r.code, r.stderr)
	}
	if out := e.ok("show", "track:"+fakespotify.TrackMaria, "--help"); !strings.Contains(out, "spindle show track <ref>") {
		t.Fatalf("subject --help:\n%s", out)
	}
	if out := e.ok("show", "--json"); !strings.Contains(out, "Available Commands") {
		t.Fatalf("show --json alone:\n%s", out)
	}
	if out := e.ok("show", "--help"); !strings.Contains(out, "can stand") {
		t.Fatalf("show --help:\n%s", out)
	}
}
