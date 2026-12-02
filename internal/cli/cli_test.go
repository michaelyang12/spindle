package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/michaelyang12/spindle/internal/config"
	"github.com/michaelyang12/spindle/internal/fakespotify"
	"github.com/michaelyang12/spindle/internal/fsutil"
	"github.com/michaelyang12/spindle/internal/spotify"
)

type cliEnv struct {
	t     *testing.T
	fake  *fakespotify.Server
	paths config.Paths
	goos  string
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
	t.Setenv("SPINDLE_LASTFM_API_KEY", "")
	t.Setenv("SPINDLE_REDIRECT_PORT", "")
	return &cliEnv{t: t, fake: fake, paths: config.Paths{ConfigDir: filepath.Join(dir, "config"), DataDir: filepath.Join(dir, "data")}, goos: "darwin"}
}

func (e *cliEnv) app(out, errb *bytes.Buffer) *app {
	return &app{
		paths:           e.paths,
		stdout:          out,
		stderr:          errb,
		spotifyAPI:      e.fake.APIURL(),
		spotifyAccounts: e.fake.AccountsURL(),
		openBrowser:     followRedirect,
		goos:            e.goos,
	}
}

func (e *cliEnv) run(args ...string) result {
	e.t.Helper()
	var out, errb bytes.Buffer
	code := e.app(&out, &errb).run(context.Background(), args)
	return result{out.String(), errb.String(), code}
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
	e.ok("config", "set", "lastfm_api_key", "secretkey9876")
	out := e.ok("config")
	if !strings.Contains(out, "abc123") || strings.Contains(out, "secretkey9876") || !strings.Contains(out, "****9876") {
		t.Fatalf("config output:\n%s", out)
	}
	var view configView
	e.jsonOK(&view, "config")
	if view.Keys[0].Key != "client_id" || view.Keys[0].Source != "file" || view.Keys[2].Value != "8765" {
		t.Fatalf("view = %+v", view)
	}
	t.Setenv("SPINDLE_CLIENT_ID", "fromenv")
	e.jsonOK(&view, "config")
	if view.Keys[0].Value != "fromenv" || !strings.HasPrefix(view.Keys[0].Source, "env") {
		t.Fatalf("env override not shown: %+v", view.Keys[0])
	}
	r := e.fail("config", "set", "nope", "x")
	if !strings.Contains(r.stderr, "unknown config key") || !strings.Contains(r.stderr, "fix: spindle config") {
		t.Fatalf("stderr = %s", r.stderr)
	}
	r = e.fail("config", "set", "redirect_port", "http")
	if !strings.Contains(r.stderr, "port number") {
		t.Fatalf("stderr = %s", r.stderr)
	}
	e.ok("config", "unset", "lastfm_api_key")
	cfg, _ := config.LoadFile(e.paths)
	if cfg.LastfmAPIKey != "" {
		t.Fatal("unset did not remove key")
	}
}

func TestErrorsNameTheFix(t *testing.T) {
	e := newCLI(t)
	r := e.fail("sync")
	if !strings.Contains(r.stderr, "fix: spindle config set client_id") {
		t.Fatalf("no client id: %s", r.stderr)
	}
	e.ok("config", "set", "client_id", "c")
	r = e.fail("sync")
	if !strings.Contains(r.stderr, "not logged in") || !strings.Contains(r.stderr, "fix: spindle auth login") {
		t.Fatalf("not logged in: %s", r.stderr)
	}
	r = e.fail("show", "track", "kerala")
	if !strings.Contains(r.stderr, "fix: spindle sync") {
		t.Fatalf("no db: %s", r.stderr)
	}
	r = e.fail("sync", "--only", "bogus", "--json")
	var ej errorJSON
	if err := json.Unmarshal([]byte(r.stderr), &ej); err != nil || ej.Fix == "" || !strings.Contains(ej.Error, "bogus") {
		t.Fatalf("json error = %q (%v)", r.stderr, err)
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
	e.ok("auth", "logout")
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
	if len(res.Steps) != 2 || res.Steps[0].Counts["tracks"] != 4 || res.Steps[1].Counts["playlists"] != 1 {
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

	out = e.ok("show", "playlist", "sunday", "--limit", "2")
	if !strings.Contains(out, "Maria") || strings.Contains(out, "Crate") || !strings.Contains(out, "2 of 3 shown") {
		t.Fatalf("show playlist:\n%s", out)
	}
	r := e.fail("show", "playlist", "Today's Top Hits")
	if !strings.Contains(r.stderr, "no playlist") {
		t.Fatalf("followed playlist should not be stored: %s", r.stderr)
	}

	r = e.fail("show", "track", "Khruangbin - ")
	if !strings.Contains(r.stderr, fakespotify.TrackMaria) || !strings.Contains(r.stderr, "spindle show track <one of the IDs above>") {
		t.Fatalf("ambiguous: %s", r.stderr)
	}

	out = e.ok("sql", "SELECT name FROM tracks ORDER BY name", "--limit", "2")
	if !strings.Contains(out, "Friday Morning") || strings.Contains(out, "Texas Sun") {
		t.Fatalf("sql:\n%s", out)
	}
	if !strings.Contains(out, "2 of 4 shown") || !strings.Contains(out, "Add WHERE or LIMIT") {
		t.Fatalf("sql footer missing:\n%s", out)
	}
	var q struct {
		Columns []string         `json:"columns"`
		Items   []map[string]any `json:"items"`
		Total   int              `json:"total"`
	}
	e.jsonOK(&q, "sql", "SELECT count(*) AS n, 'x' AS s FROM saved_tracks")
	if len(q.Columns) != 2 || q.Columns[0] != "n" || q.Items[0]["n"].(float64) != 4 {
		t.Fatalf("sql json = %+v", q)
	}
	r = e.fail("sql", "DELETE FROM saved_tracks")
	if !strings.Contains(r.stderr, "readonly") && !strings.Contains(r.stderr, "read-only") && !strings.Contains(r.stderr, "query_only") {
		t.Fatalf("write not rejected: %s", r.stderr)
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
	unlock, err := fsutil.Lock(e.paths.SyncLock(), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	r := e.fail("sync")
	if !strings.Contains(r.stderr, "another spindle sync is running") {
		t.Fatalf("stderr = %s", r.stderr)
	}
}
