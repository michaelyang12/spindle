package config

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func gone(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("%s still exists (%v)", path, err)
	}
}

// oldLayout writes the files of a spindle from before accounts.
func oldLayout(t *testing.T) Paths {
	base := Paths{ConfigDir: t.TempDir(), DataDir: t.TempDir()}
	d, c := base.DataDir, base.ConfigDir
	write(t, filepath.Join(d, "spindle.db"), "db")
	write(t, filepath.Join(d, "spindle.db-wal"), "wal")
	write(t, filepath.Join(d, "spindle.db-shm"), "shm")
	write(t, filepath.Join(d, "backups", "spindle-2026-12-01.db"), "b1")
	write(t, filepath.Join(d, "plans", "job-x.json"), "p")
	write(t, filepath.Join(d, "jobs", "mesa.json"), "j")
	write(t, filepath.Join(d, "sync.log"), "log")
	write(t, filepath.Join(d, "sync.lock"), "")
	write(t, filepath.Join(d, "crontab.2026-12-01.txt"), "mine")
	write(t, filepath.Join(c, "token.json"), "tok")
	write(t, filepath.Join(c, "token.json.lock"), "")
	write(t, filepath.Join(c, "config.json"), `{"client_id": "x"}`)
	return base
}

func TestMigrateMovesTheOldLayout(t *testing.T) {
	base := oldLayout(t)
	if !NeedsMigration(base) {
		t.Fatal("old layout not detected")
	}
	dst := base.Account(DefaultAccount)
	var rewritten string
	moved, err := Migrate(base, func(db string) error {
		rewritten = db
		// The folders have not moved yet; the database has, with its WAL.
		if read(t, db+"-wal") != "wal" || read(t, filepath.Join(base.DataDir, "plans", "job-x.json")) != "p" {
			t.Fatal("rewrite ran at the wrong moment")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if rewritten != dst.DBFile() || len(moved) != 9 {
		t.Fatalf("rewrite %q, moved %+v", rewritten, moved)
	}
	for rel, want := range map[string]string{"spindle.db": "db", "spindle.db-wal": "wal", "spindle.db-shm": "shm",
		"backups/spindle-2026-12-01.db": "b1", "plans/job-x.json": "p", "jobs/mesa.json": "j", "sync.log": "log"} {
		if got := read(t, filepath.Join(dst.DataDir, rel)); got != want {
			t.Errorf("%s = %q", rel, got)
		}
		gone(t, filepath.Join(base.DataDir, rel))
	}
	if read(t, dst.TokenFile()) != "tok" {
		t.Fatal("token not moved")
	}
	gone(t, filepath.Join(base.ConfigDir, "token.json"))
	// Unknown files, the shared config and the old lock stay.
	if read(t, filepath.Join(base.DataDir, "crontab.2026-12-01.txt")) != "mine" || read(t, base.ConfigFile()) == "" {
		t.Fatal("left files changed")
	}
	if _, err := os.Stat(filepath.Join(base.DataDir, "sync.lock")); err != nil {
		t.Fatal(err)
	}
	if NeedsMigration(base) {
		t.Fatal("still needs migration")
	}
	if moved, err := Migrate(base, nil); err != nil || len(moved) != 0 {
		t.Fatalf("second run: %+v, %v", moved, err)
	}
}

func TestMigrateFinishesAnInterruptedRun(t *testing.T) {
	base := oldLayout(t)
	dst := base.Account(DefaultAccount)
	// A run stopped after moving the database and its WAL, but not the
	// shared memory file, the folders or the token; an earlier version's
	// job has since started a new sync.log in the root.
	write(t, filepath.Join(dst.DataDir, "spindle.db"), "db")
	write(t, filepath.Join(dst.DataDir, "spindle.db-wal"), "wal")
	write(t, filepath.Join(dst.DataDir, "sync.log"), "older log")
	write(t, filepath.Join(dst.DataDir, "backups", "spindle-2026-11-30.db"), "b0")
	os.Remove(filepath.Join(base.DataDir, "spindle.db"))
	os.Remove(filepath.Join(base.DataDir, "spindle.db-wal"))
	if !NeedsMigration(base) {
		t.Fatal("half-moved layout not detected")
	}
	rewrites := 0
	if _, err := Migrate(base, func(string) error { rewrites++; return nil }); err != nil {
		t.Fatal(err)
	}
	if rewrites != 1 || read(t, filepath.Join(dst.DataDir, "spindle.db-shm")) != "shm" || read(t, dst.TokenFile()) != "tok" {
		t.Fatalf("not finished: rewrites %d", rewrites)
	}
	// Backups merged; the root folder is gone.
	if read(t, filepath.Join(dst.DataDir, "backups", "spindle-2026-11-30.db")) != "b0" ||
		read(t, filepath.Join(dst.DataDir, "backups", "spindle-2026-12-01.db")) != "b1" {
		t.Fatal("backups not merged")
	}
	gone(t, filepath.Join(base.DataDir, "backups"))
	// A log whose destination exists stays where it is.
	if read(t, filepath.Join(base.DataDir, "sync.log")) != "log" || read(t, filepath.Join(dst.DataDir, "sync.log")) != "older log" {
		t.Fatal("logs overwritten")
	}
	if NeedsMigration(base) {
		t.Fatal("still needs migration")
	}
}

func TestMigrateNeverOverwrites(t *testing.T) {
	base := oldLayout(t)
	dst := base.Account(DefaultAccount)
	write(t, dst.TokenFile(), "another login")
	_, err := Migrate(base, func(string) error { t.Fatal("rewrite ran"); return nil })
	var conflict *MoveConflictError
	if !errors.As(err, &conflict) || conflict.From != filepath.Join(base.ConfigDir, "token.json") || conflict.To != dst.TokenFile() {
		t.Fatalf("err = %v", err)
	}
	// Nothing moved.
	if read(t, filepath.Join(base.DataDir, "spindle.db")) != "db" || read(t, dst.TokenFile()) != "another login" {
		t.Fatal("files moved despite the conflict")
	}
	gone(t, dst.DBFile())
	// A conflicting entry of a merged folder refuses too.
	os.Remove(dst.TokenFile())
	write(t, filepath.Join(dst.DataDir, "plans", "job-x.json"), "other")
	if _, err := Migrate(base, nil); !errors.As(err, &conflict) || conflict.To != filepath.Join(dst.DataDir, "plans", "job-x.json") {
		t.Fatalf("folder conflict: %v", err)
	}
}

func TestNoOldLayout(t *testing.T) {
	base := Paths{ConfigDir: t.TempDir(), DataDir: t.TempDir()}
	write(t, base.ConfigFile(), "{}")
	write(t, filepath.Join(base.DataDir, "sync.log"), "a log a job recreated")
	write(t, filepath.Join(base.DataDir, "crontab.txt"), "mine")
	if NeedsMigration(base) {
		t.Fatal("shared config, logs and unknown files are not the old layout")
	}
}
