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
	_, err = db.Exec(`INSERT INTO playlists (id, name, owner_id) VALUES ('p', 'P', 'me');
		INSERT INTO playlist_snapshots (playlist_id, snapshot_id, captured_at) VALUES ('p', 's', 'now');
		INSERT INTO playlist_items (playlist_id, snapshot_id, position, uri) VALUES ('p', 's', 0, 'spotify:track:x')`)
	if err != nil {
		t.Fatal(err)
	}
	ms, err := migrations()
	if err != nil {
		t.Fatal(err)
	}
	rebuild := migration{version: len(ms) + 1, name: "rebuild", sql: `
		CREATE TABLE playlist_snapshots_new (
			playlist_id TEXT NOT NULL REFERENCES playlists (id),
			snapshot_id TEXT NOT NULL,
			captured_at TEXT NOT NULL,
			source      TEXT NOT NULL DEFAULT 'sync' CHECK (source IN ('sync', 'apply', 'undo')),
			PRIMARY KEY (playlist_id, snapshot_id)
		);
		INSERT INTO playlist_snapshots_new SELECT playlist_id, snapshot_id, captured_at, source FROM playlist_snapshots;
		DROP TABLE playlist_snapshots;
		ALTER TABLE playlist_snapshots_new RENAME TO playlist_snapshots;`}
	if err := migrateWith(ctx, db.DB, append(ms, rebuild)); err != nil {
		t.Fatal(err)
	}
	var n int
	db.QueryRow(`SELECT count(*) FROM playlist_items`).Scan(&n)
	if n != 1 {
		t.Fatalf("playlist_items = %d after rebuild, want 1", n)
	}
	var fk int
	for range 3 {
		db.QueryRow(`PRAGMA foreign_keys`).Scan(&fk)
		if fk != 1 {
			t.Fatal("foreign keys left off after migration")
		}
	}
	bad := migration{version: len(ms) + 2, name: "bad", sql: `INSERT INTO playlist_items (playlist_id, snapshot_id, position, uri) VALUES ('nope', 'x', 0, 'u')`}
	if err := migrateWith(ctx, db.DB, append(ms, rebuild, bad)); err == nil {
		t.Fatal("migration breaking foreign keys was committed")
	}
}
