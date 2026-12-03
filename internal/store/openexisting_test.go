package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
)

// olderDB makes a database two migrations behind this binary.
func olderDB(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "spindle.db")
	db, err := sql.Open("sqlite", dsn(path, "_pragma=foreign_keys(1)&_pragma=journal_mode(wal)"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ms, err := migrations()
	if err != nil {
		t.Fatal(err)
	}
	if err := migrateWith(context.Background(), db, ms[:len(ms)-2]); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestOpenExistingRefusesOtherVersions(t *testing.T) {
	if _, err := OpenExisting(filepath.Join(t.TempDir(), "none.db"), true); !errors.Is(err, ErrNoDatabase) {
		t.Fatalf("missing = %v", err)
	}
	path := olderDB(t)
	for _, ro := range []bool{true, false} {
		var mr *MigrationRequiredError
		if _, err := OpenExisting(path, ro); !errors.As(err, &mr) || mr.DB != SchemaVersion()-2 || mr.Supported != SchemaVersion() {
			t.Fatalf("older (read-only %v) = %v", ro, err)
		}
	}
	if v, _ := ReadSchemaVersion(path); v != SchemaVersion()-2 {
		t.Fatalf("OpenExisting migrated the database to %d", v)
	}

	res, err := Migrate(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	if res.From != SchemaVersion()-2 || res.To != SchemaVersion() || len(res.Applied) != 2 || res.Applied[1].Version != SchemaVersion() {
		t.Fatalf("migrate = %+v", res)
	}
	for _, a := range res.Applied {
		if a.Name == "" || filepath.Ext(a.Name) != "" || a.Name[0] < 'a' {
			t.Fatalf("applied name %q", a.Name)
		}
	}
	db, err := OpenExisting(path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE x (a)`); err == nil {
		t.Fatal("read-only open accepted a write")
	}
	if res, err := Migrate(context.Background(), path); err != nil || len(res.Applied) != 0 || res.From != res.To {
		t.Fatalf("second migrate = %+v %v", res, err)
	}
	if _, err := Migrate(context.Background(), filepath.Join(t.TempDir(), "none.db")); !errors.Is(err, ErrNoDatabase) {
		t.Fatalf("migrate with no database = %v", err)
	}
}

func TestOpenExistingRefusesNewer(t *testing.T) {
	path := olderDB(t)
	raw, err := sql.Open("sqlite", dsn(path, ""))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`PRAGMA user_version = 999`); err != nil {
		t.Fatal(err)
	}
	raw.Close()
	var ne *SchemaNewerError
	if _, err := OpenExisting(path, true); !errors.As(err, &ne) || ne.DB != 999 {
		t.Fatalf("newer = %v", err)
	}
	if _, err := Migrate(context.Background(), path); !errors.As(err, &ne) {
		t.Fatalf("migrate newer = %v", err)
	}
}
