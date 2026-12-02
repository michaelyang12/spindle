package store_test

import (
	"context"
	"database/sql"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/michaelyang12/spindle/internal/fakespotify"
	"github.com/michaelyang12/spindle/internal/store"
)

func exec(t *testing.T, db *store.DB, q string, args ...any) {
	t.Helper()
	if _, err := db.Exec(q, args...); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

func affinity(t *testing.T, db *store.DB, id string) float64 {
	t.Helper()
	var s float64
	if err := db.QueryRow(`SELECT score FROM track_affinity WHERE track_id = ?`, id).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestTrackAffinityWeights(t *testing.T) {
	db := openTemp(t)
	seed(t, db)
	if got := affinity(t, db, fakespotify.TrackTexasSun); got != 3 {
		t.Fatalf("saved only = %v, want 3", got)
	}
	if got := affinity(t, db, fakespotify.TrackMaria); got != 0 {
		t.Fatalf("no signals = %v", got)
	}
	exec(t, db, `INSERT INTO playlists (id, name, owner_id, snapshot_id) VALUES ('p1', 'P1', 'me', 's'), ('p2', 'P2', 'me', 's')`)
	exec(t, db, `INSERT INTO playlist_snapshots (playlist_id, snapshot_id, captured_at) VALUES ('p1', 's', 'x'), ('p2', 's', 'x')`)
	exec(t, db, `INSERT INTO playlist_items (playlist_id, snapshot_id, position, uri, track_id) VALUES
		('p1', 's', 0, 'u', ?1), ('p1', 's', 1, 'u', ?1), ('p2', 's', 0, 'u', ?1)`, fakespotify.TrackMaria)
	if got := affinity(t, db, fakespotify.TrackMaria); got != 2 {
		t.Fatalf("two playlists (one twice) = %v, want 2", got)
	}
	exec(t, db, `INSERT INTO top_items (kind, range, rank, item_id, captured_at) VALUES ('track', 'short_term', 1, ?1, 'a'), ('track', 'long_term', 26, ?1, 'a')`, fakespotify.TrackMaria)
	if got := affinity(t, db, fakespotify.TrackMaria); got != 2+2*1.0+4*0.5 {
		t.Fatalf("with top ranks = %v, want 6", got)
	}
	now := time.Now().UTC()
	exec(t, db, `INSERT INTO plays (played_at, track_id) VALUES (?, ?), (?, ?)`,
		now.Format(store.PlayTimeFormat), fakespotify.TrackKerala, now.Add(-30*24*time.Hour).Format(store.PlayTimeFormat), fakespotify.TrackKerala)
	want := 0.5 * (1 + math.Exp(-1))
	if got := affinity(t, db, fakespotify.TrackKerala); math.Abs(got-want) > 0.002 {
		t.Fatalf("plays = %v, want %v", got, want)
	}
	for i := range 40 {
		exec(t, db, `INSERT INTO plays (played_at, track_id) VALUES (?, ?)`, now.Add(-time.Duration(i+1)*time.Minute).Format(store.PlayTimeFormat), fakespotify.TrackBreak)
	}
	if got := affinity(t, db, fakespotify.TrackBreak); got != 5 {
		t.Fatalf("play cap = %v, want 0.5*10", got)
	}
	f, err := store.AffinityFormula(context.Background(), db)
	if err != nil || f == "" {
		t.Fatal(err)
	}
}

func TestFindMatchesEveryWordAcrossNames(t *testing.T) {
	ctx := context.Background()
	db := openTemp(t)
	seed(t, db)
	exec(t, db, `INSERT INTO playlists (id, name, description, owner_id, snapshot_id, managed) VALUES
		('p1', 'Sunday Slow', 'for MARÍA mornings', 'me', 's', 1), ('p2', 'Gone', '', 'me', 's', 0)`)
	exec(t, db, `UPDATE playlists SET removed_at = 'x' WHERE id = 'p2'`)

	res, err := store.Find(ctx, db, []string{"khruangbin", "maria"}, store.FindTypes, 20, "")
	if err != nil {
		t.Fatal(err)
	}
	if res.Total != 1 || res.Items[0].ID != fakespotify.TrackMaria {
		t.Fatalf("artist+title words = %+v", res)
	}
	res, _ = store.Find(ctx, db, []string{"MARÍA"}, store.FindTypes, 20, "")
	types := map[string]int{}
	for _, r := range res.Items {
		types[r.Type]++
	}
	if types["track"] != 1 || types["playlist"] != 1 {
		t.Fatalf("accent/case folding = %+v", res.Items)
	}
	res, _ = store.Find(ctx, db, []string{"gone"}, []string{"playlist"}, 20, "")
	if res.Total != 0 {
		t.Fatal("removed playlist found")
	}
	res, _ = store.Find(ctx, db, []string{"100%"}, store.FindTypes, 20, "")
	if res.Total != 0 {
		t.Fatal("LIKE wildcard not escaped")
	}
	res, _ = store.Find(ctx, db, []string{"khruangbin"}, store.FindTypes, 2, "hint")
	if res.Total < 3 || res.Shown != 2 || res.Hint != "hint" {
		t.Fatalf("limit = %+v", res)
	}
	if res.Items[0].Type != "track" || res.Items[1].Type != "artist" {
		t.Fatalf("rows not shared across types: %+v", res.Items)
	}
}

func TestTopItemsAndTags(t *testing.T) {
	ctx := context.Background()
	db := openTemp(t)
	seed(t, db)
	exec(t, db, `UPDATE artists SET genres = '["psych rock","funk"]' WHERE id = ?`, fakespotify.ArtistKhruangbin)
	exec(t, db, `UPDATE artists SET genres = '["downtempo","funk"]' WHERE id = ?`, fakespotify.ArtistBonobo)
	exec(t, db, `INSERT INTO top_items (kind, range, rank, item_id, captured_at) VALUES
		('artist', 'medium_term', 1, ?1, '2026-11-01T00:00:00.000Z'), ('artist', 'medium_term', 2, ?2, '2026-11-01T00:00:00.000Z'),
		('artist', 'medium_term', 1, ?2, '2026-11-02T00:00:00.000Z'), ('artist', 'medium_term', 2, ?1, '2026-11-02T00:00:00.000Z'),
		('artist', 'medium_term', 3, ?3, '2026-11-02T00:00:00.000Z')`,
		fakespotify.ArtistKhruangbin, fakespotify.ArtistBonobo, fakespotify.ArtistLeon)
	top, err := store.TopItems(ctx, db, "artist", "medium_term", 20, "")
	if err != nil {
		t.Fatal(err)
	}
	if top.Total != 3 || top.Items[0].ID != fakespotify.ArtistBonobo || *top.Items[0].PrevRank != 2 || !top.Items[2].New {
		t.Fatalf("top = %+v", top)
	}
	tags, err := store.TopTags(ctx, db, "medium_term", 20, "")
	if err != nil {
		t.Fatal(err)
	}
	if tags.Total != 3 || tags.Items[0].Tag != "funk" || tags.Items[0].Score != 1.98 || tags.Items[0].Artists != 2 {
		t.Fatalf("tags = %+v", tags)
	}
	empty, err := store.TopItems(ctx, db, "track", "short_term", 20, "")
	if err != nil || empty.CapturedAt != "" || empty.Total != 0 {
		t.Fatalf("empty = %+v, %v", empty, err)
	}
}

func TestBackupDailyAndPruned(t *testing.T) {
	ctx := context.Background()
	db := openTemp(t)
	seed(t, db)
	dir := filepath.Join(t.TempDir(), "backups")
	day := time.Date(2026, 11, 1, 9, 0, 0, 0, time.Local)
	for i := range 9 {
		res, err := db.Backup(ctx, dir, day.AddDate(0, 0, i), 7)
		if err != nil || !res.Made {
			t.Fatalf("day %d: %+v %v", i, res, err)
		}
	}
	res, err := db.Backup(ctx, dir, day.AddDate(0, 0, 8).Add(time.Hour), 7)
	if err != nil || res.Made {
		t.Fatalf("same-day backup made again: %+v %v", res, err)
	}
	all, _ := store.Backups(dir)
	if len(all) != 7 || filepath.Base(all[0]) != "spindle-2026-11-03.db" {
		t.Fatalf("backups = %v", all)
	}
	copyDB, err := sql.Open("sqlite", "file:"+all[6]+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer copyDB.Close()
	var n int
	if err := copyDB.QueryRow(`SELECT count(*) FROM tracks`).Scan(&n); err != nil || n == 0 {
		t.Fatalf("backup content: %d %v", n, err)
	}
	if fi, _ := os.Stat(dir); fi.Mode().Perm() != 0o700 {
		t.Fatalf("backup dir mode %v", fi.Mode())
	}
}

func TestProfileOnEmptyAndSeededLibrary(t *testing.T) {
	ctx := context.Background()
	db := openTemp(t)
	p, err := store.BuildProfile(ctx, db, 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Gaps) < 2 || p.SavedTracks != 0 {
		t.Fatalf("empty profile = %+v", p)
	}
	seed(t, db)
	exec(t, db, `INSERT INTO plays (played_at, track_id) VALUES (?, ?)`, time.Now().UTC().Format(store.PlayTimeFormat), fakespotify.TrackMaria)
	p, err = store.BuildProfile(ctx, db, 5)
	if err != nil {
		t.Fatal(err)
	}
	if p.SavedTracks != 1 || p.Plays != 1 || p.Plays7d != 1 || len(p.OnRepeat) != 1 || len(p.Affinity) == 0 || len(p.Decades) == 0 {
		t.Fatalf("profile = %+v", p)
	}
}
