package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/michaelyang12/spindle/internal/config"
	"github.com/michaelyang12/spindle/internal/fakespotify"
	"github.com/michaelyang12/spindle/internal/fsutil"
	"github.com/michaelyang12/spindle/internal/store"
)

// oldInstall syncs the default account, then moves its files to the root,
// where spindle kept them before accounts, with a plan file, a job file
// and a file of the user's own beside them.
func (e *cliEnv) oldInstall() (planFile string) {
	e.t.Helper()
	e.login()
	e.seedLibrary()
	e.ok("sync", "--backup")
	planFile = filepath.Join(e.paths.DataDir, "plans", "mine.json")
	if err := os.MkdirAll(filepath.Dir(planFile), 0o700); err != nil {
		e.t.Fatal(err)
	}
	os.WriteFile(planFile, []byte(`{"ops": []}`), 0o600)
	db, err := store.Open(e.paths.DBFile())
	if err != nil {
		e.t.Fatal(err)
	}
	rootPlan := filepath.Join(e.base.DataDir, "plans", "mine.json")
	if _, err := store.InsertPlanLog(context.Background(), db, &store.PlanLog{Action: "check", Hash: "h", Plan: "{}", File: rootPlan, Status: "ok", State: "{}"}); err != nil {
		e.t.Fatal(err)
	}
	db.Close()
	entries, err := os.ReadDir(e.paths.DataDir)
	if err != nil {
		e.t.Fatal(err)
	}
	for _, en := range entries {
		if en.Name() == "sync.lock" {
			continue
		}
		if err := os.Rename(filepath.Join(e.paths.DataDir, en.Name()), filepath.Join(e.base.DataDir, en.Name())); err != nil {
			e.t.Fatal(err)
		}
	}
	if err := os.Rename(e.paths.TokenFile(), filepath.Join(e.base.ConfigDir, "token.json")); err != nil {
		e.t.Fatal(err)
	}
	os.RemoveAll(filepath.Join(e.base.DataDir, "accounts"))
	os.RemoveAll(filepath.Join(e.base.ConfigDir, "accounts"))
	os.WriteFile(filepath.Join(e.base.DataDir, "crontab.2026-12-01.txt"), []byte("mine"), 0o600)
	return rootPlan
}

func TestOldLayoutMovesIntoDefault(t *testing.T) {
	e := newCLI(t)
	rootPlan := e.oldInstall()
	if !config.NeedsMigration(e.base) {
		t.Fatal("no old layout to test")
	}
	// Any command moves it first; --json stdout stays clean.
	r := e.run("account", "ls", "--json")
	var list struct {
		Items []accountInfo
	}
	if r.code != 0 || json.Unmarshal([]byte(r.stdout), &list) != nil {
		t.Fatalf("account ls: %d\n%s\n%s", r.code, r.stdout, r.stderr)
	}
	if !strings.Contains(r.stderr, "spindle moved spindle.db") || !strings.Contains(r.stderr, "token.json") || strings.Count(r.stderr, "\n") != 1 {
		t.Fatalf("stderr: %q", r.stderr)
	}
	if len(list.Items) != 1 || list.Items[0].Name != "default" || list.Items[0].UserID != fakespotify.MeID || !list.Items[0].LoggedIn {
		t.Fatalf("accounts after the move: %+v", list.Items)
	}
	if config.NeedsMigration(e.base) {
		t.Fatal("old layout still there")
	}
	if _, err := os.Stat(filepath.Join(e.base.DataDir, "crontab.2026-12-01.txt")); err != nil {
		t.Fatal("a file of the user's was moved")
	}
	if b, _ := store.Backups(e.paths.BackupDir()); len(b) != 1 {
		t.Fatalf("backups = %v", b)
	}
	saved, _ := config.LoadAccounts(e.base)
	if saved.Schedule != "default" || saved.Current != "" {
		t.Fatalf("account.json = %+v", saved)
	}
	// Paths stored in the database followed the plans folder.
	var log struct {
		Items []store.PlanLogEntry
	}
	e.jsonOK(&log, "plan", "log")
	want := filepath.Join(e.paths.DataDir, "plans", "mine.json")
	found := false
	for _, it := range log.Items {
		found = found || it.File == want
		if it.File == rootPlan {
			t.Fatalf("stale path kept: %+v", it)
		}
	}
	if !found {
		t.Fatalf("plan log = %+v", log.Items)
	}
	// It works as before, and the next command moves nothing.
	r = e.run("sync")
	if r.code != 0 || strings.Contains(r.stderr, "spindle moved") {
		t.Fatalf("sync after the move: %d %s", r.code, r.stderr)
	}
	if e.dbUser("default") != fakespotify.MeID {
		t.Fatal("database owner lost")
	}
}

func TestOldLayoutWaitsForARunningSync(t *testing.T) {
	e := newCLI(t)
	e.oldInstall()
	old := lockWait
	lockWait = 0
	t.Cleanup(func() { lockWait = old })
	unlock, err := fsutil.Lock(context.Background(), filepath.Join(e.base.DataDir, "sync.lock"), 0)
	if err != nil {
		t.Fatal(err)
	}
	if ej := e.errJSON("profile"); ej.Code != exitRateLimit {
		t.Fatalf("with the old lock held: %+v", ej)
	}
	// A scheduled run logs that it skipped and exits 0.
	r := e.run("tick", "--quiet")
	if r.code != 0 || !strings.Contains(r.stderr, "skipped: another spindle sync is running") {
		t.Fatalf("quiet tick: %d %s", r.code, r.stderr)
	}
	if !config.NeedsMigration(e.base) || config.AccountExists(e.base, "default") {
		t.Fatal("moved while the lock was held")
	}
	unlock()
	e.ok("profile")
	if config.NeedsMigration(e.base) {
		t.Fatal("not moved once the lock was free")
	}
}

func TestOldLayoutNeverOverwrites(t *testing.T) {
	e := newCLI(t)
	e.oldInstall()
	if err := os.MkdirAll(e.paths.ConfigDir, 0o700); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(e.paths.TokenFile(), []byte(`{"access_token": "other"}`), 0o600)
	ej := e.errJSON("profile")
	src := filepath.Join(e.base.ConfigDir, "token.json")
	if ej.Code != exitError || ej.Fix != "mv "+src+" "+src+".old" || !strings.Contains(ej.Error, "already exists") {
		t.Fatalf("conflict: %+v", ej)
	}
	if _, err := os.Stat(filepath.Join(e.base.DataDir, "spindle.db")); err != nil {
		t.Fatal("moved despite the conflict")
	}
	// Setting the old file aside, as the fix says, lets the rest move.
	if err := os.Rename(src, src+".old"); err != nil {
		t.Fatal(err)
	}
	e.ok("profile")
	if _, err := os.Stat(e.paths.DBFile()); err != nil {
		t.Fatal("database not moved")
	}
}
