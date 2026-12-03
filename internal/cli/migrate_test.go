package cli

import (
	"database/sql"
	"fmt"
	"testing"

	"github.com/michaelyang12/spindle/internal/store"
)

// setUserVersion stamps the test database with another schema version.
func setUserVersion(t *testing.T, path string, v int) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, v)); err != nil {
		t.Fatal(err)
	}
}

func TestMigrate(t *testing.T) {
	e := newCLI(t)
	var m migrateData
	e.docOK("migrate", &m, "migrate")
	if m.Outcome != "no_database" || m.FromVersion != nil || m.ToVersion != nil || len(m.Applied) != 0 || m.Path != e.paths.DBFile() {
		t.Fatalf("no database = %+v", m)
	}
	if r, ej := e.failJSON("show", "track", "kerala"); ej.Code != "no_database" || r.code != exitNotFound {
		t.Fatalf("read before sync = %d %+v", r.code, ej)
	}
	e.login()
	e.ok("sync")
	e.docOK("migrate", &m, "migrate")
	if m.Outcome != "up_to_date" || *m.FromVersion != store.SchemaVersion() || *m.ToVersion != store.SchemaVersion() {
		t.Fatalf("up to date = %+v", m)
	}

	// migrate takes sync.lock: a running sync or apply makes it wait, then
	// fail with the holder.
	noLockWait(t)
	release := e.holdSyncLock()
	r, ej := e.failJSON("migrate")
	if holder, _ := ej.Details["holder"].(map[string]any); ej.Code != "locked" || r.code != exitRateLimit || holder["command"] != "plan apply" {
		t.Fatalf("migrate while locked = %d %+v", r.code, ej)
	}
	release()

	path := e.paths.DBFile()
	setUserVersion(t, path, store.SchemaVersion()-1)
	for _, args := range [][]string{{"show", "track", "kerala"}, {"vocab", "add", "brand-new", "--kind", "mood"}, {"plan", "log"}} {
		r, ej := e.failJSON(args...)
		if ej.Code != "db_migration_required" || r.code != exitVersion || fixArgv(ej) != "spindle migrate" ||
			ej.Details["db_version"] != float64(store.SchemaVersion()-1) {
			t.Fatalf("%v on an older database = %d %+v", args, r.code, ej)
		}
	}
	if v, _ := store.ReadSchemaVersion(path); v != store.SchemaVersion()-1 {
		t.Fatalf("a refused command migrated the database to %d", v)
	}

	setUserVersion(t, path, store.SchemaVersion()+1)
	for _, args := range [][]string{{"show", "track", "kerala"}, {"migrate"}, {"sync"}} {
		if r, ej := e.failJSON(args...); ej.Code != "db_schema_newer" || r.code != exitVersion {
			t.Fatalf("%v on a newer database = %d %+v", args, r.code, ej)
		}
	}
}
