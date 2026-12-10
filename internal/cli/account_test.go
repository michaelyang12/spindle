package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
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
// browser flow; the shared client ID serves it.
func (e *cliEnv) loginAccount(name string) {
	e.t.Helper()
	tok := &spotify.Token{AccessToken: "access-0", RefreshToken: "refresh-0", Scope: strings.Join(spotify.Scopes, " "), ExpiresAt: time.Now().Add(time.Hour)}
	if err := spotify.SaveToken(e.base.Account(name).TokenFile(), tok); err != nil {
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
	id, _, err := dbOwner(context.Background(), e.base.Account(name).DBFile())
	if err != nil {
		e.t.Fatalf("account %s: %v", name, err)
	}
	return id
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

func TestAccountSelectionAndSharedConfig(t *testing.T) {
	e := newCLI(t)
	view := func(args ...string) configView {
		t.Helper()
		var v configView
		e.jsonOK(&v, append([]string{"config"}, args...)...)
		return v
	}
	// No account yet: default, which the first login creates.
	if v := view(); v.Account != (config.Selection{Name: "default", Source: config.FromFallback}) {
		t.Fatalf("no accounts: %+v", v)
	}
	// config set writes the shared file; only --account writes an account's.
	e.ok("config", "set", "client_id", "shared-client")
	e.ok("config", "set", "redirect_port", "9001", "--account", "sam")
	if c, err := config.LoadFile(e.base.Account("sam")); err != nil || c.RedirectPort != 9001 || c.ClientID != "" {
		t.Fatalf("sam's config = %+v, %v", c, err)
	}
	if c, _ := config.LoadFile(e.base); c.ClientID != "shared-client" || c.RedirectPort != 0 {
		t.Fatalf("shared config = %+v", c)
	}
	// One account, whatever its name, is used.
	v := view()
	if v.Account != (config.Selection{Name: "sam", Source: config.FromOnly}) || v.Paths["db"] != e.base.Account("sam").DBFile() {
		t.Fatalf("one account: %+v", v)
	}
	if v.Keys[0].Value != "shared-client" || v.Keys[0].Source != "shared" || v.Keys[1].Value != "9001" || v.Keys[1].Source != "account" {
		t.Fatalf("keys: %+v", v.Keys)
	}
	// An account's own client_id overrides the shared one.
	e.ok("config", "set", "client_id", "amys-app", "--account", "amy")
	if v := view("--account", "amy"); v.Keys[0].Value != "amys-app" || v.Keys[0].Source != "account" {
		t.Fatalf("override: %+v", v.Keys)
	}
	// Two accounts and nothing choosing: commands refuse, naming them.
	ej := e.errJSON("sync")
	if ej.Code != exitNotFound || ej.Fix != "spindle account use <name>" || len(ej.Candidates) != 2 || ej.Candidates[0].ID != "amy" {
		t.Fatalf("ambiguous: %+v", ej)
	}
	if v := view(); v.Account.Name != "" {
		t.Fatalf("config with no account chosen: %+v", v)
	}
	t.Setenv(config.AccountEnv, "sam")
	if v := view(); v.Account != (config.Selection{Name: "sam", Source: config.FromEnv}) {
		t.Fatalf("env: %+v", v)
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
	t.Setenv(config.AccountEnv, "")
	if ej := e.errJSON("config", "--account", "Sam"); ej.Code != exitUsage || ej.Fix != "spindle account ls" {
		t.Fatalf("bad name: %+v", ej)
	}
	// A named account must exist, or a typo would create a second one.
	if ej := e.errJSON("sync", "--account", "sma"); ej.Code != exitNotFound || !strings.Contains(ej.Note, "auth login --account sma") {
		t.Fatalf("unknown account: %+v", ej)
	}
	if config.AccountExists(e.base, "sma") {
		t.Fatal("a failed command created an account")
	}
	t.Setenv(config.AccountEnv, "../x")
	if r := e.fail("profile"); r.code != exitUsage || !strings.Contains(r.stderr, "SPINDLE_ACCOUNT is set to") {
		t.Fatalf("bad env: %d %s", r.code, r.stderr)
	}
}

func TestFixesNameTheChosenAccount(t *testing.T) {
	e := newCLI(t)
	e.ok("config", "set", "client_id", "shared-client")
	if got := e.errJSON("sync").Fix; got != "spindle auth login" {
		t.Fatalf("first account fix = %q", got)
	}
	if got := e.errJSON("sync", "--account", "default").Fix; got != "spindle auth login --account default" {
		t.Fatalf("flag fix = %q", got)
	}
	e.ok("config", "set", "redirect_port", "9001", "--account", "sam")
	e.ok("account", "use", "sam")
	if got := e.errJSON("sync").Fix; got != "spindle auth login --account sam" {
		t.Fatalf("saved account fix = %q", got)
	}
	if r := e.fail("sync"); !strings.Contains(r.stderr, "fix: spindle auth login --account sam") {
		t.Fatalf("text fix: %s", r.stderr)
	}
}

func TestTwoAccountsSideBySide(t *testing.T) {
	e := newCLI(t)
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
	sam := e.base.Account("sam")
	if e.dbUser("default") != fakespotify.MeID || e.dbUser("sam") != "samuser" {
		t.Fatalf("owners: default %q, sam %q", e.dbUser("default"), e.dbUser("sam"))
	}
	if b, _ := store.Backups(sam.BackupDir()); len(b) != 1 {
		t.Fatalf("sam's backups = %v", b)
	}
	if b, _ := store.Backups(e.paths.BackupDir()); len(b) != 0 {
		t.Fatalf("the default account got sam's backup: %v", b)
	}
	// sam's own playlists only: the fake's are the default user's.
	var pl, plDefault struct{ Total int }
	e.jsonOK(&pl, "playlist", "ls", "--account", "sam")
	e.jsonOK(&plDefault, "playlist", "ls", "--account", "default")
	if pl.Total != 0 || plDefault.Total != 1 {
		t.Fatalf("playlists: sam %d, default %d", pl.Total, plDefault.Total)
	}

	var list struct {
		Items []accountInfo
		Total int
	}
	e.jsonOK(&list, "account", "ls")
	if list.Total != 2 || list.Items[0].Active || list.Items[1].Active {
		t.Fatalf("accounts with none chosen = %+v", list)
	}
	e.jsonOK(&list, "account", "ls", "--account", "sam")
	d, s := list.Items[0], list.Items[1]
	if d.Name != "default" || d.Active || d.Saved || d.UserID != fakespotify.MeID || d.ClientID != "shared" || !d.LoggedIn {
		t.Fatalf("default = %+v", d)
	}
	if s.Name != "sam" || !s.Active || s.Source != config.FromFlag || s.UserID != "samuser" || s.DisplayName != "Sam" ||
		s.ClientID != "shared" || s.Database != sam.DBFile() {
		t.Fatalf("sam = %+v", s)
	}
	out := e.ok("account", "ls")
	if !strings.Contains(out, "shared") || !strings.Contains(out, "Spindle Tester") || !strings.Contains(out, "Nothing chooses an account") {
		t.Fatalf("account ls:\n%s", out)
	}
}

func TestQuietRunsUseTheScheduleAccount(t *testing.T) {
	e := newCLI(t)
	e.login()
	e.loginAccount("sam")
	// Without a schedule account, a scheduled run naming none cannot pick.
	if r := e.fail("tick", "--quiet"); r.code != exitNotFound {
		t.Fatalf("quiet tick, two accounts: %d %s", r.code, r.stderr)
	}
	if err := config.SaveAccounts(e.base, config.Accounts{Current: "sam", Schedule: "default"}); err != nil {
		t.Fatal(err)
	}
	// A job installed before accounts names none: it keeps syncing the
	// account its files moved into, whatever account use saved.
	e.ok("tick", "--quiet")
	if e.dbUser("default") != fakespotify.MeID {
		t.Fatal("the schedule account was not synced")
	}
	if _, err := os.Stat(e.base.Account("sam").DBFile()); !os.IsNotExist(err) {
		t.Fatalf("a quiet run used the saved account: %v", err)
	}
}

func TestAccountUse(t *testing.T) {
	e := newCLI(t)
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
	saved, _ := config.LoadAccounts(e.base)
	if saved.Current != "sam" || !slices.Contains([]string{""}, saved.Schedule) {
		t.Fatalf("account.json = %+v", saved)
	}
}
