package store

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestCurrentStateMigration(t *testing.T) {
	db, ms := openAt(t, filepath.Join(t.TempDir(), "old.db"), 8)
	if ms[8].name != "0009_current_state.sql" {
		t.Fatalf("migration 9 is %s", ms[8].name)
	}
	ctx := context.Background()
	// p1 has two stored versions (s1 then s2, current); p2 one. Plan 1's
	// apply started from s1 and plan 2's from a version never stored.
	_, err := db.ExecContext(ctx, `
		INSERT INTO playlists (id, name, owner_id, snapshot_id) VALUES ('p1', 'P1', 'me', 's2'), ('p2', 'P2', 'me', 't1');
		INSERT INTO playlist_snapshots (playlist_id, snapshot_id, captured_at) VALUES ('p1', 's1', 'a'), ('p1', 's2', 'b'), ('p2', 't1', 'a');
		INSERT INTO playlist_items (playlist_id, snapshot_id, position, uri) VALUES
			('p1', 's1', 0, 'spotify:track:b'), ('p1', 's1', 1, NULL), ('p1', 's1', 2, 'spotify:track:a'),
			('p1', 's2', 0, 'spotify:track:c'),
			('p2', 't1', 0, 'spotify:track:x'), ('p2', 't1', 1, 'spotify:track:y');
		INSERT INTO plan_log (id, action, plan_hash, plan, status, state, created_at) VALUES
			(1, 'check', 'h1', '{}', 'ok', '{"before":{"p1":{"snapshot":"s1","name":"P1","description":""}}}', 'a'),
			(2, 'apply', 'h1', '{}', 'ok', '{"before":{"p1":{"snapshot":"s1","name":"P1","description":""}},"requests":[]}', 'a'),
			(3, 'apply', 'h2', '{}', 'ok', '{"before":{"p2":{"snapshot":"gone","name":"P2","description":""}},"requests":[]}', 'b'),
			(4, 'check', 'h3', '{}', 'ok', '{"before":{}}', 'c');`)
	if err != nil {
		t.Fatal(err)
	}
	if err := migrateWith(ctx, db, ms); err != nil {
		t.Fatal(err)
	}

	before := func(id int64, pl string) (items []string, has bool) {
		t.Helper()
		var state string
		if err := db.QueryRow(`SELECT state FROM plan_log WHERE id = ?`, id).Scan(&state); err != nil {
			t.Fatal(err)
		}
		var st struct {
			Before map[string]struct {
				Snapshot string    `json:"snapshot"`
				Items    *[]string `json:"items"`
			} `json:"before"`
		}
		if err := json.Unmarshal([]byte(state), &st); err != nil {
			t.Fatal(err)
		}
		b := st.Before[pl]
		if b.Items == nil {
			return nil, false
		}
		return *b.Items, true
	}
	if items, has := before(2, "p1"); !has || !slices.Equal(items, []string{"spotify:track:b", "spotify:track:a"}) {
		t.Fatalf("plan 2 before p1 = %v (has %v), want s1's entries in order without the unavailable one", items, has)
	}
	if _, has := before(3, "p2"); has {
		t.Fatal("plan 3's before got items although its snapshot was never stored")
	}

	var checks []int64
	rows, err := db.Query(`SELECT id FROM plan_log WHERE action = 'check' ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id int64
		rows.Scan(&id)
		checks = append(checks, id)
	}
	rows.Close()
	if !slices.Equal(checks, []int64{4}) {
		t.Fatalf("checks left = %v, want only the unapplied one (4)", checks)
	}

	count := func(q string) int {
		t.Helper()
		var n int
		if err := db.QueryRow(q).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := count(`SELECT count(*) FROM playlist_items`); n != 3 {
		t.Fatalf("playlist_items = %d, want the current 1 + 2", n)
	}
	if n := count(`SELECT count(*) FROM playlist_current WHERE playlist_id = 'p1' AND uri = 'spotify:track:c' AND snapshot_id = 's2'`); n != 1 {
		t.Fatal("playlist_current lost p1's current entry")
	}
	if n := count(`SELECT count(*) FROM sqlite_master WHERE name = 'playlist_snapshots'`); n != 0 {
		t.Fatal("playlist_snapshots still exists")
	}
	if n := count(`SELECT count(*) FROM track_affinity`); n < 0 {
		t.Fatal("track_affinity unreadable")
	}
}

func TestPruneChecks(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "spindle.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	old := time.Now().Add(-CheckRetention - time.Hour).UTC().Format(time.RFC3339)
	recent := Now()
	_, err = db.ExecContext(ctx, `INSERT INTO plan_log (id, action, plan_hash, plan, status, created_at) VALUES
		(1, 'check', 'applied', '{}', 'ok', ?2),
		(2, 'apply', 'applied', '{}', 'ok', ?2),
		(3, 'check', 'applied', '{}', 'ok', ?2),
		(4, 'check', 'stale', '{}', 'ok', ?1),
		(5, 'check', 'pending', '{}', 'ok', ?2),
		(6, 'apply', 'old', '{}', 'ok', ?1)`, old, recent)
	if err != nil {
		t.Fatal(err)
	}
	if err := PruneChecks(ctx, db); err != nil {
		t.Fatal(err)
	}
	var ids []int64
	rows, err := db.Query(`SELECT id FROM plan_log ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		rows.Scan(&id)
		ids = append(ids, id)
	}
	// Gone: the check its plan's apply came after (1) and the 30-day-old
	// unapplied check (4). Kept: applies of any age, a check made after
	// its plan's apply (3), and a recent unapplied check (5).
	if !slices.Equal(ids, []int64{2, 3, 5, 6}) {
		t.Fatalf("plan_log ids = %v, want [2 3 5 6]", ids)
	}
}

func TestPruneJobApplies(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "spindle.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	old := time.Now().Add(-JobApplyRetention - time.Hour).UTC().Format(time.RFC3339)
	_, err = db.ExecContext(ctx, `INSERT INTO plan_log (id, action, plan_hash, plan, file, status, created_at) VALUES
		(1, 'apply', 'a', '{}', 'job:x', 'ok', ?1),
		(2, 'apply', 'b', '{}', 'job:x', 'partial', ?1),
		(3, 'apply', 'c', '{}', 'plans/mine.json', 'ok', ?1),
		(4, 'check', 'd', '{}', 'job:x', 'ok', ?1),
		(5, 'apply', 'e', '{}', 'job:x', 'ok', ?2)`, old, Now())
	if err != nil {
		t.Fatal(err)
	}
	n, err := PruneJobApplies(ctx, db, JobApplyRetention)
	if err != nil || n != 2 {
		t.Fatalf("pruned %d: %v", n, err)
	}
	var ids []int64
	rows, err := db.Query(`SELECT id FROM plan_log ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		rows.Scan(&id)
		ids = append(ids, id)
	}
	// Kept: a stopped job apply (2), an apply of a hand-written plan (3) and
	// a recent job apply (5).
	if !slices.Equal(ids, []int64{2, 3, 5}) {
		t.Fatalf("left %v", ids)
	}
}
