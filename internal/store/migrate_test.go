package store

import (
	"context"
	"database/sql"
	"github.com/michaelyang12/spindle/internal/planfile"
	"maps"
	"path/filepath"
	"slices"
	"strings"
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

// Migration 10 drops the Last.fm tables, view and sync step results.
func TestDropLastfmMigration(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", dsn(filepath.Join(t.TempDir(), "spindle.db"), "_pragma=foreign_keys(1)"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ms, err := migrations()
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(ms, func(m migration) bool { return strings.Contains(m.name, "drop_lastfm") })
	if i < 0 {
		t.Fatal("no drop_lastfm migration")
	}
	if err := migrateWith(ctx, db, ms[:i]); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO artist_tags (artist_key, tag, count, rank) VALUES ('khruangbin', 'funk', 100, 1)`,
		`INSERT INTO similar_cache (kind, seed_key, rank, artist, match) VALUES ('artist', 'khruangbin', 1, 'Tycho', 0.5)`,
		`INSERT INTO lastfm_fetches (method, key, fetched_at, status) VALUES ('artist.getTopTags', 'khruangbin', 'now', 'ok')`,
		`INSERT INTO sync_state (key, value, updated_at) VALUES ('step.tags.last_run', '{}', 'now'), ('step.plays.last_run', '{}', 'now')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if err := migrateWith(ctx, db, ms); err != nil {
		t.Fatal(err)
	}
	var left int
	db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name IN ('artist_tags', 'track_tags', 'similar_cache', 'lastfm_fetches', 'artist_tag_map')`).Scan(&left)
	if left != 0 {
		t.Fatalf("%d Last.fm tables or views left", left)
	}
	var keys string
	db.QueryRow(`SELECT group_concat(key) FROM sync_state WHERE key LIKE 'step.%'`).Scan(&keys)
	if keys != "step.plays.last_run" {
		t.Fatalf("sync_state step keys = %q", keys)
	}
}

// 0012 rehashes recorded plans with plan hash v1, so a stopped apply
// recorded under the old hash still matches its plan file.
func TestPlanHashMigration(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", dsn(filepath.Join(t.TempDir(), "spindle.db"), "_pragma=foreign_keys(1)"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ms, err := migrations()
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(ms, func(m migration) bool { return strings.Contains(m.name, "plan_hash_v1") })
	if i < 0 {
		t.Fatal("no plan_hash_v1 migration")
	}
	if err := migrateWith(ctx, db, ms[:i]); err != nil {
		t.Fatal(err)
	}
	// The contract-1 canonical form: description kept, no version.
	old := `{"description":"d","ops":[{"op":"add","playlist":"37i9dQZF1DXcBWIGoYBM5M","tracks":["spotify:track:2V5VQIpKLaIAuuKfWcl9Sq"],"position":0}]}`
	for _, row := range []struct{ status, plan string }{{"partial", old}, {"ok", "not a plan"}} {
		if _, err := db.Exec(`INSERT INTO plan_log (action, plan_hash, plan, status, created_at) VALUES ('apply', 'oldhash', ?, ?, 'now')`, row.plan, row.status); err != nil {
			t.Fatal(err)
		}
	}
	if err := migrateWith(ctx, db, ms); err != nil {
		t.Fatal(err)
	}
	var hashes []string
	rows, err := db.Query(`SELECT plan_hash FROM plan_log ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var h string
		rows.Scan(&h)
		hashes = append(hashes, h)
	}
	rows.Close()
	want := planfile.HashJSON([]byte(`{"version": 1, "ops": [{"op": "add", "playlist": "spotify:playlist:37i9dQZF1DXcBWIGoYBM5M", "position": 0, "tracks": ["spotify:track:2V5VQIpKLaIAuuKfWcl9Sq"]}]}`))
	if len(hashes) != 2 || hashes[0] != want || hashes[1] != "oldhash" {
		t.Fatalf("hashes = %q, want [%s oldhash]", hashes, want)
	}
}

// Migration 0014 backfills causes only from the exact prefixes earlier
// versions generated (decision D11); everything else reads requested.
func TestJudgmentCauseBackfill(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", dsn(filepath.Join(t.TempDir(), "spindle.db"), "_pragma=foreign_keys(1)"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ms, err := migrations()
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(ms, func(m migration) bool { return strings.Contains(m.name, "judgment_causes") })
	if i < 0 {
		t.Fatal("no judgment_causes migration")
	}
	if err := migrateWith(ctx, db, ms[:i]); err != nil {
		t.Fatal(err)
	}
	rows := []struct{ op, tag, reason, at string }{
		{"remove", "low", "replaced by peak: loud", "t1"},         // 1 energy_replaced, peak
		{"add", "peak", "loud", "t1"},                             // 2 requested
		{"remove", "dark", "renamed to moody: clearer", "t2"},     // 3 vocab_renamed, moody
		{"add", "warm", "renamed to warm: clearer", "t2"},         // 4 vocab_renamed, dark
		{"remove", "calm", "merged into warm: same", "t3"},        // 5 vocab_merged, warm
		{"remove", "focus", "tag retired: unused", "t4"},          // 6 vocab_retired
		{"remove", "dinner", "replaced by the user's call", "t5"}, // 7 requested: no ': '
		{"add", "party", "Renamed to party: by hand", "t6"},       // 8 requested: case differs
	}
	for _, r := range rows {
		if _, err := db.Exec(`INSERT INTO judgments (subject_type, subject_id, op, tag, reason, created_at) VALUES ('track', 'x', ?, ?, ?, ?)`,
			r.op, r.tag, r.reason, r.at); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`INSERT INTO judgments (subject_type, subject_id, op, tag, reason, created_at) VALUES ('track', 'x', 'remove', 'dark', 'renamed to warm: clearer', 't2')`); err != nil {
		t.Fatal(err)
	}
	if err := migrateWith(ctx, db, ms); err != nil {
		t.Fatal(err)
	}
	got := map[int64]string{}
	cr, err := db.Query(`SELECT judgment_id, cause, coalesce(cause_ref, '-') FROM judgment_causes`)
	if err != nil {
		t.Fatal(err)
	}
	for cr.Next() {
		var id int64
		var cause, ref string
		cr.Scan(&id, &cause, &ref)
		got[id] = cause + " " + ref
	}
	cr.Close()
	want := map[int64]string{1: "energy_replaced peak", 3: "vocab_renamed moody", 4: "vocab_renamed dark", 5: "vocab_merged warm",
		6: "vocab_retired -", 9: "vocab_renamed warm"}
	if !maps.Equal(got, want) {
		t.Fatalf("causes = %v, want %v", got, want)
	}
	if _, err := db.Exec(`UPDATE judgment_causes SET cause = 'vocab_merged' WHERE judgment_id = 1`); err == nil {
		t.Fatal("a cause was updated")
	}
}
