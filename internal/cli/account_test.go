package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/michaelyang12/spindle/internal/config"
	"github.com/michaelyang12/spindle/internal/fakespotify"
	"github.com/michaelyang12/spindle/internal/fsutil"
	"github.com/michaelyang12/spindle/internal/spotify"
	"github.com/michaelyang12/spindle/internal/store"
)

// loginAccount writes a valid token for the named account, skipping the
// browser flow; the default account's client ID serves it.
func (e *cliEnv) loginAccount(name string) {
	e.t.Helper()
	tok := &spotify.Token{AccessToken: "access-0", RefreshToken: "refresh-0", Scope: strings.Join(spotify.Scopes, " "), ExpiresAt: time.Now().Add(time.Hour)}
	if err := spotify.SaveToken(e.paths.Account(name).TokenFile(), tok); err != nil {
		e.t.Fatal(err)
	}
}

// switchUser makes the fake answer as another Spotify user.
func (e *cliEnv) switchUser(id, name string) {
	e.fake.Lock()
	defer e.fake.Unlock()
	e.fake.Me = json.RawMessage(fmt.Sprintf(`{"id": %q, "display_name": %q, "type": "user"}`, id, name))
	e.fake.MeUserID = id
}

// dbUser reads which user an account's database belongs to.
func (e *cliEnv) dbUser(name string) string {
	e.t.Helper()
	id, _, err := dbOwner(context.Background(), e.paths.Account(name).DBFile())
	if err != nil {
		e.t.Fatalf("account %s: %v", name, err)
	}
	return id
}

func TestAccountPrecedence(t *testing.T) {
	e := newCLI(t)
	t.Setenv(config.AccountEnv, "")
	e.ok("config", "set", "client_id", "base-client")
	e.ok("config", "set", "redirect_port", "9001", "--account", "sam")
	if c, err := config.LoadFile(e.paths.Account("sam")); err != nil || c.RedirectPort != 9001 || c.ClientID != "" {
		t.Fatalf("sam's config = %+v, %v", c, err)
	}
	if c, _ := config.LoadFile(e.paths); c.RedirectPort != 0 {
		t.Fatalf("the default account's config changed: %+v", c)
	}
	view := func(args ...string) configView {
		t.Helper()
		var v configView
		e.jsonOK(&v, append([]string{"config"}, args...)...)
		return v
	}
	if v := view(); v.Account != (config.Selection{Name: "default", Source: config.FromFallback}) || v.Paths["db"] != e.paths.DBFile() {
		t.Fatalf("no account chosen: %+v", v)
	}
	t.Setenv(config.AccountEnv, "sam")
	v := view()
	if v.Account != (config.Selection{Name: "sam", Source: config.FromEnv}) || v.Paths["token"] != e.paths.Account("sam").TokenFile() {
		t.Fatalf("env: %+v", v)
	}
	if v.Keys[0].Value != "base-client" || v.Keys[0].Source != "default account" {
		t.Fatalf("client_id not inherited: %+v", v.Keys)
	}
	if v := view("--account", "amy"); v.Account != (config.Selection{Name: "amy", Source: config.FromFlag}) {
		t.Fatalf("flag over env: %+v", v)
	}
	t.Setenv(config.AccountEnv, "")
	e.ok("account", "use", "amy")
	if v := view(); v.Account != (config.Selection{Name: "amy", Source: config.FromSaved}) {
		t.Fatalf("saved: %+v", v)
	}
	t.Setenv(config.AccountEnv, "sam")
	if v := view(); v.Account.Name != "sam" {
		t.Fatalf("env over saved: %+v", v)
	}
	if v := view("--account", "default"); v.Account != (config.Selection{Name: "default", Source: config.FromFlag}) {
		t.Fatalf("flag over saved: %+v", v)
	}
	t.Setenv(config.AccountEnv, "")
	e.ok("account", "use", "default")
	if v := view(); v.Account.Source != config.FromFallback {
		t.Fatalf("account use default: %+v", v)
	}
	r := e.fail("config", "--account", "Sam", "--json")
	var ej errorJSON
	if json.Unmarshal([]byte(r.stderr), &ej) != nil || ej.Code != exitUsage || ej.Fix != "spindle account ls" {
		t.Fatalf("bad name: %d %s", r.code, r.stderr)
	}
	t.Setenv(config.AccountEnv, "../x")
	if r := e.fail("config"); r.code != exitUsage || !strings.Contains(r.stderr, "SPINDLE_ACCOUNT is set to") {
		t.Fatalf("bad env: %d %s", r.code, r.stderr)
	}
}

func TestFixesNameTheChosenAccount(t *testing.T) {
	e := newCLI(t)
	t.Setenv(config.AccountEnv, "")
	e.ok("config", "set", "client_id", "base-client")
	fix := func(args ...string) string {
		t.Helper()
		r := e.fail(append(args, "--json")...)
		var ej errorJSON
		if err := json.Unmarshal([]byte(r.stderr), &ej); err != nil {
			t.Fatalf("%v: %s", err, r.stderr)
		}
		return ej.Fix
	}
	if got := fix("sync"); got != "spindle auth login" {
		t.Fatalf("default account fix = %q", got)
	}
	if got := fix("sync", "--account", "sam"); got != "spindle auth login --account sam" {
		t.Fatalf("flag fix = %q", got)
	}
	if got := fix("sync", "--account", "default"); got != "spindle auth login --account default" {
		t.Fatalf("explicit default fix = %q", got)
	}
	e.ok("account", "use", "sam")
	if got := fix("sync"); got != "spindle auth login --account sam" {
		t.Fatalf("saved account fix = %q", got)
	}
	r := e.fail("sync")
	if !strings.Contains(r.stderr, "fix: spindle auth login --account sam") {
		t.Fatalf("text fix: %s", r.stderr)
	}
}

func TestTwoAccountsSideBySide(t *testing.T) {
	e := newCLI(t)
	t.Setenv(config.AccountEnv, "")
	e.login()
	e.seedLibrary()
	e.ok("sync")
	e.switchUser("samuser", "Sam")
	e.loginAccount("sam")
	// sam syncs while the default account's sync lock is held.
	unlock, err := fsutil.Lock(context.Background(), e.paths.SyncLock(), 0)
	if err != nil {
		t.Fatal(err)
	}
	e.ok("sync", "--account", "sam", "--backup")
	unlock()
	sam := e.paths.Account("sam")
	if e.dbUser("default") != fakespotify.MeID || e.dbUser("sam") != "samuser" {
		t.Fatalf("owners: default %q, sam %q", e.dbUser("default"), e.dbUser("sam"))
	}
	if b, _ := store.Backups(sam.BackupDir()); len(b) != 1 {
		t.Fatalf("sam's backups = %v", b)
	}
	if b, _ := store.Backups(e.paths.BackupDir()); len(b) != 0 {
		t.Fatalf("the default account got sam's backup: %v", b)
	}
	if _, err := os.Stat(filepath.Join(e.paths.DataDir, "accounts", "sam", "spindle.db")); err != nil {
		t.Fatal(err)
	}
	// sam's own playlists only: the fake's are the default user's.
	var pl struct{ Total int }
	e.jsonOK(&pl, "playlist", "ls", "--account", "sam")
	var plDefault struct{ Total int }
	e.jsonOK(&plDefault, "playlist", "ls")
	if pl.Total != 0 || plDefault.Total != 1 {
		t.Fatalf("playlists: sam %d, default %d", pl.Total, plDefault.Total)
	}

	var list struct {
		Items []accountInfo
		Total int
	}
	e.jsonOK(&list, "account", "ls", "--account", "sam")
	if list.Total != 2 {
		t.Fatalf("accounts = %+v", list)
	}
	d, s := list.Items[0], list.Items[1]
	if d.Name != "default" || d.Active || !d.Saved || d.UserID != fakespotify.MeID || d.ClientID != "own" || !d.LoggedIn {
		t.Fatalf("default = %+v", d)
	}
	if s.Name != "sam" || !s.Active || s.Source != config.FromFlag || s.UserID != "samuser" || s.DisplayName != "Sam" ||
		s.ClientID != "default account" || s.Database != sam.DBFile() {
		t.Fatalf("sam = %+v", s)
	}
	out := e.ok("account", "ls")
	if !strings.Contains(out, "default account") || !strings.Contains(out, "Spindle Tester") {
		t.Fatalf("account ls:\n%s", out)
	}
}

func TestQuietRunsIgnoreTheSavedAccount(t *testing.T) {
	e := newCLI(t)
	t.Setenv(config.AccountEnv, "")
	e.login()
	e.ok("account", "use", "sam")
	// The scheduled job of an earlier version names no account: it must
	// keep syncing the default account.
	e.ok("tick", "--quiet")
	if e.dbUser("default") != fakespotify.MeID {
		t.Fatal("the default account was not synced")
	}
	if _, err := os.Stat(e.paths.Account("sam").DBFile()); !os.IsNotExist(err) {
		t.Fatalf("a quiet run used the saved account: %v", err)
	}
}

func TestAccountUse(t *testing.T) {
	e := newCLI(t)
	t.Setenv(config.AccountEnv, "")
	var res map[string]any
	e.jsonOK(&res, "account", "use", "sam")
	if res["account"] != "sam" || res["exists"] != false || res["logged_in"] != false {
		t.Fatalf("use = %v", res)
	}
	if out := e.ok("account", "use", "sam"); !strings.Contains(out, "spindle auth login --account sam") {
		t.Fatalf("use output:\n%s", out)
	}
	if r := e.fail("account", "use", "Not OK"); r.code != exitUsage {
		t.Fatalf("bad name: %d %s", r.code, r.stderr)
	}
}
