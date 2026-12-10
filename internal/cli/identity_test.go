package cli

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/michaelyang12/spindle/internal/config"
	"github.com/michaelyang12/spindle/internal/fakespotify"
	"github.com/michaelyang12/spindle/internal/spotify"
	"github.com/michaelyang12/spindle/internal/store"
)

// meCalls counts GET /v1/me requests (not /v1/me/...).
func (e *cliEnv) meCalls() int {
	n := 0
	for _, r := range e.fake.RequestLog() {
		if r == "GET /v1/me" || strings.HasPrefix(r, "GET /v1/me?") {
			n++
		}
	}
	return n
}

func (e *cliEnv) errJSON(args ...string) errorJSON {
	e.t.Helper()
	r := e.fail(append(args, "--json")...)
	lines := strings.Split(strings.TrimSpace(r.stderr), "\n")
	var ej errorJSON
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &ej); err != nil {
		e.t.Fatalf("%v: %s", err, r.stderr)
	}
	return ej
}

func TestLoginRefusesAnotherUsersDatabase(t *testing.T) {
	e := newCLI(t)
	t.Setenv(config.AccountEnv, "")
	e.login()
	e.ok("sync")
	before, _ := spotify.LoadToken(e.paths.TokenFile())

	e.switchUser("samuser", "Sam")
	port := strconv.Itoa(freePort(t))
	ej := e.errJSON("auth", "login", "--port", port)
	if ej.Code != exitAuth || ej.Fix != "spindle auth login --account <new account name>" ||
		!strings.Contains(ej.Error, "Spindle Tester (spindletester)") || !strings.Contains(ej.Error, "Sam (samuser)") {
		t.Fatalf("login into the wrong account: %+v", ej)
	}
	if after, _ := spotify.LoadToken(e.paths.TokenFile()); after.AccessToken != before.AccessToken {
		t.Fatalf("the refused login was saved: %+v", after)
	}

	// The same login into an account of its own works and creates it.
	out := e.ok("auth", "login", "--port", port, "--account", "sam")
	if !strings.Contains(out, "Sam (samuser)") || !strings.Contains(out, "sam") {
		t.Fatalf("login output:\n%s", out)
	}
	tok, err := spotify.LoadToken(e.paths.Account("sam").TokenFile())
	if err != nil || tok.UserID != "samuser" || tok.DisplayName != "Sam" {
		t.Fatalf("sam's token = %+v, %v", tok, err)
	}
	// Now the fix names the account that user already has.
	if ej := e.errJSON("auth", "login", "--port", port); ej.Fix != "spindle auth login --account sam" {
		t.Fatalf("fix = %q", ej.Fix)
	}
	e.ok("sync", "--account", "sam")
	if e.dbUser("sam") != "samuser" {
		t.Fatalf("sam's database belongs to %q", e.dbUser("sam"))
	}
}

func TestSyncRefusesAnotherUsersLogin(t *testing.T) {
	e := newCLI(t)
	t.Setenv(config.AccountEnv, "")
	e.login()
	e.seedLibrary()
	e.ok("sync")
	e.ok("account", "use", "sam")
	e.loginAccount("sam")
	e.switchUser("samuser", "Sam")
	e.ok("sync")
	if e.dbUser("sam") != "samuser" {
		t.Fatal("sam's account was not synced")
	}

	// A token saved before spindle recorded users, now for another user
	// (e.g. copied over): the default account's database must stay its own.
	e.ok("account", "use", "default")
	e.login()
	calls := e.meCalls()
	ej := e.errJSON("sync")
	if ej.Code != exitAuth || ej.Fix != "spindle auth login" || !strings.Contains(ej.Note, "pass --account sam") {
		t.Fatalf("sync with another user's login: %+v", ej)
	}
	if got := e.meCalls() - calls; got != 1 {
		t.Fatalf("checking the login cost %d /me calls, want 1", got)
	}
	tok, _ := spotify.LoadToken(e.paths.TokenFile())
	if tok.UserID != "samuser" {
		t.Fatalf("the login's user was not recorded: %+v", tok)
	}
	if e.dbUser("default") != fakespotify.MeID {
		t.Fatalf("the default database now belongs to %q", e.dbUser("default"))
	}
	// Recorded: later checks cost nothing, and every Spotify command refuses.
	calls = e.meCalls()
	path := e.writePlan("p.json", map[string]any{"ops": []map[string]any{
		{"op": "create", "name": "New", "tracks": []string{uri(fakespotify.TrackFriday)}},
	}})
	for _, args := range [][]string{{"tick"}, {"sync", "--only", "plays"}, {"plan", "check", path}, {"plan", "apply", path}, {"resolve", "Nobody - Nothing"}} {
		if ej := e.errJSON(args...); ej.Code != exitAuth || ej.Fix != "spindle auth login" {
			t.Fatalf("%v: %+v", args, ej)
		}
	}
	if got := e.meCalls() - calls; got != 0 {
		t.Fatalf("recorded logins still cost %d /me calls", got)
	}
	var st authStatus
	e.jsonOK(&st, "auth", "status")
	if st.Account != "default" || st.UserID != "samuser" || st.DatabaseUserID != fakespotify.MeID {
		t.Fatalf("auth status = %+v", st)
	}
	// Back to the right user: syncing works again.
	e.switchUser(fakespotify.MeID, "Spindle Tester")
	e.login()
	e.ok("sync")
}

func TestLoginRecordedFirstSyncCostsNoMe(t *testing.T) {
	e := newCLI(t)
	t.Setenv(config.AccountEnv, "")
	e.login()
	tok, _ := spotify.LoadToken(e.paths.TokenFile())
	tok.UserID, tok.DisplayName = fakespotify.MeID, "Spindle Tester"
	if err := spotify.SaveToken(e.paths.TokenFile(), tok); err != nil {
		t.Fatal(err)
	}
	// A database that records no user takes the login's.
	db, err := store.Open(e.paths.DBFile())
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
	e.ok("sync", "--only", "plays")
	if e.meCalls() != 0 || e.dbUser("default") != fakespotify.MeID {
		t.Fatalf("me calls %d, owner %q", e.meCalls(), e.dbUser("default"))
	}
	if _, name, err := dbOwner(context.Background(), e.paths.DBFile()); err != nil || name != "Spindle Tester" {
		t.Fatalf("display name not seeded: %q, %v", name, err)
	}
}
