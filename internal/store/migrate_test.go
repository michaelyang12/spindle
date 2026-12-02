package store

import (
	"context"
	"path/filepath"
	"testing"
)

// A migration that rebuilds a parent table must not cascade-delete children.
func TestTableRebuildMigrationKeepsChildren(t *testing.T) {
	ctx := context.Background()
	db, err := Open(filepath.Join(t.TempDir(), "spindle.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ms, err := migrations()
	if err != nil {
		t.Fatal(err)
	}
	// Its own parent and child tables, so the test does not depend on
	// spindle's schema.
	fixture := migration{version: len(ms) + 1, name: "fixture", sql: `
		CREATE TABLE test_parent (id TEXT PRIMARY KEY, name TEXT NOT NULL);
		CREATE TABLE test_child (parent_id TEXT NOT NULL REFERENCES test_parent (id) ON DELETE CASCADE, n INTEGER NOT NULL);
		INSERT INTO test_parent (id, name) VALUES ('p', 'P');
		INSERT INTO test_child (parent_id, n) VALUES ('p', 1);`}
	rebuild := migration{version: len(ms) + 2, name: "rebuild", sql: `
		CREATE TABLE test_parent_new (id TEXT PRIMARY KEY, name TEXT NOT NULL, note TEXT);
		INSERT INTO test_parent_new (id, name) SELECT id, name FROM test_parent;
		DROP TABLE test_parent;
		ALTER TABLE test_parent_new RENAME TO test_parent;`}
	if err := migrateWith(ctx, db.DB, append(ms, fixture, rebuild)); err != nil {
		t.Fatal(err)
	}
	var n int
	db.QueryRow(`SELECT count(*) FROM test_child`).Scan(&n)
	if n != 1 {
		t.Fatalf("test_child = %d after rebuild, want 1", n)
	}
	var fk int
	for range 3 {
		db.QueryRow(`PRAGMA foreign_keys`).Scan(&fk)
		if fk != 1 {
			t.Fatal("foreign keys left off after migration")
		}
	}
	bad := migration{version: len(ms) + 3, name: "bad", sql: `INSERT INTO playlist_items (playlist_id, position, uri) VALUES ('nope', 0, 'u')`}
	if err := migrateWith(ctx, db.DB, append(ms, fixture, rebuild, bad)); err == nil {
		t.Fatal("migration breaking foreign keys was committed")
	}
}
