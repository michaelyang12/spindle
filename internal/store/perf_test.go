package store_test

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/michaelyang12/spindle/internal/store"
)

// seedBig stores a large library for benchmarks: 20000 tracks (10000 liked, 2000 artists), 30 playlists of
// 1000 entries and one of n entries ("big"), and 20000 plays.
func seedBig(b testing.TB, n int) *store.DB {
	b.Helper()
	db, err := store.Open(filepath.Join(b.TempDir(), "spindle.db"))
	if err != nil {
		b.Fatal(err)
	}
	ctx := context.Background()
	for _, q := range []string{
		`WITH RECURSIVE c(i) AS (SELECT 0 UNION ALL SELECT i+1 FROM c WHERE i < 1999) INSERT INTO artists (id, name) SELECT 'ar'||i, 'Artist '||i FROM c`,
		`WITH RECURSIVE c(i) AS (SELECT 0 UNION ALL SELECT i+1 FROM c WHERE i < 1999) INSERT INTO albums (id, name, release_date, raw, fetched_at) SELECT 'al'||i, 'Album '||i, '2010-01-01', '{}', 'x' FROM c`,
		`WITH RECURSIVE c(i) AS (SELECT 0 UNION ALL SELECT i+1 FROM c WHERE i < 19999) INSERT INTO tracks (id, name, album_id, duration_ms, raw, fetched_at) SELECT 't'||i, 'Track '||i, 'al'||(i%2000), 200000, '{}', 'x' FROM c`,
		`INSERT INTO track_artists (track_id, position, artist_id) SELECT id, 0, 'ar'||(CAST(substr(id,2) AS INT)%2000) FROM tracks`,
		`INSERT INTO track_artists (track_id, position, artist_id) SELECT id, 1, 'ar'||((CAST(substr(id,2) AS INT)+7)%2000) FROM tracks WHERE CAST(substr(id,2) AS INT) % 3 = 0`,
		`INSERT INTO saved_tracks (track_id, added_at) SELECT id, '2024-01-01T00:00:00Z' FROM tracks WHERE CAST(substr(id,2) AS INT) < 10000`,
		`WITH RECURSIVE c(i) AS (SELECT 0 UNION ALL SELECT i+1 FROM c WHERE i < 19999) INSERT INTO plays (played_at, track_id) SELECT strftime('%Y-%m-%dT%H:%M:%fZ', 'now', '-'||i||' minutes'), 't'||(i*7%20000) FROM c`,
		`WITH RECURSIVE c(i) AS (SELECT 0 UNION ALL SELECT i+1 FROM c WHERE i < 29) INSERT INTO playlists (id, name, owner_id, snapshot_id, total) SELECT 'p'||i, 'Playlist '||i, 'me', 's', 1000 FROM c`,
		`INSERT INTO playlists (id, name, owner_id, snapshot_id, total) VALUES ('big', 'Big', 'me', 's', ?1)`,
		`WITH RECURSIVE c(i) AS (SELECT 0 UNION ALL SELECT i+1 FROM c WHERE i < 29999) INSERT INTO playlist_items (playlist_id, position, uri, track_id, added_at) SELECT 'p'||(i/1000), i%1000, 'spotify:track:t'||(i*13%20000), 't'||(i*13%20000), '2020-01-01T00:00:00Z' FROM c`,
		`WITH RECURSIVE c(i) AS (SELECT 0 UNION ALL SELECT i+1 FROM c WHERE i < ?1 - 1) INSERT INTO playlist_items (playlist_id, position, uri, track_id, added_at) SELECT 'big', i, 'spotify:track:t'||(i*17%20000), 't'||(i*17%20000), '2020-01-01T00:00:00Z' FROM c`,
	} {
		var args []any
		if strings.Contains(q, "?1") {
			args = []any{n}
		}
		if _, err := db.ExecContext(ctx, q, args...); err != nil {
			b.Fatalf("%v\n%s", err, q)
		}
	}
	return db
}

// Benchmarks on a 20000-track library: a lookup must not cost a scan of
// every track (go test ./internal/store -run ^$ -bench .).

func BenchmarkShowPlaylistPage(b *testing.B) {
	db := seedBig(b, 2000)
	defer db.Close()
	ctx := context.Background()
	b.ResetTimer()
	for range b.N {
		if _, err := store.ShowPlaylist(ctx, db, "big", 20, 1000); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkTrackAffinityLookup(b *testing.B) {
	db := seedBig(b, 10)
	defer db.Close()
	ctx := context.Background()
	b.ResetTimer()
	for range b.N {
		var s float64
		if err := db.QueryRowContext(ctx, `SELECT score FROM track_affinity WHERE track_id = 't5'`).Scan(&s); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkTrackAffinityTop(b *testing.B) {
	db := seedBig(b, 10)
	defer db.Close()
	ctx := context.Background()
	b.ResetTimer()
	for range b.N {
		var s float64
		if err := db.QueryRowContext(ctx, `SELECT max(score) FROM track_affinity`).Scan(&s); err != nil {
			b.Fatal(err)
		}
	}
}
