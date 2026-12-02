package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/michaelyang12/spindle/internal/spotify"
)

const (
	rawArtist = `{"external_urls":{"spotify":"https://open.spotify.com/artist/a1"},"href":"https://api.spotify.com/v1/artists/a1","id":"a1","name":"Khruangbin","type":"artist","uri":"spotify:artist:a1"}`
	rawAlbum  = `{"album_type":"album","artists":[` + rawArtist + `],"external_urls":{"spotify":"https://open.spotify.com/album/al1"},"href":"https://api.spotify.com/v1/albums/al1","id":"al1","images":[{"height":640,"url":"https://i.scdn.co/image/ab67","width":640}],"is_playable":true,"name":"Con Todo El Mundo","release_date":"2018-01-26","release_date_precision":"day","total_tracks":10,"type":"album","uri":"spotify:album:al1"}`
)

// Each case is a Spotify object, how spindle stores it, and the trimmed raw
// both new rows and migration 0008 must end up with.
var rawCases = []struct {
	kind, id, in, want string
}{
	{"track", "t1",
		`{"album":` + rawAlbum + `,"artists":[` + rawArtist + `],"disc_number":1,"duration_ms":196000,"explicit":false,"external_ids":{"isrc":"US3DF1700103","ean":"0123"},"external_urls":{"spotify":"https://open.spotify.com/track/t1"},"href":"https://api.spotify.com/v1/tracks/t1","id":"t1","is_local":false,"is_playable":true,"name":"Maria También","popularity":50,"restrictions":{"reason":"market"},"track_number":2,"type":"track","uri":"spotify:track:t1"}`,
		`{"external_ids":{"ean":"0123"},"is_local":false,"is_playable":true,"popularity":50,"restrictions":{"reason":"market"}}`},
	{"track", "t2",
		`{"album":{"id":null,"name":"Unreleased"},"artists":[` + rawArtist + `,{"id":null,"name":"A Guest"}],"external_ids":{"isrc":"X"},"id":"t2","is_playable":true,"name":"Demo","type":"track","uri":"spotify:track:t2"}`,
		`{"album":{"id":null,"name":"Unreleased"},"artists":[` + rawArtist + `,{"id":null,"name":"A Guest"}],"is_playable":true}`},
	{"album", "al1", rawAlbum,
		`{"images":[{"height":640,"url":"https://i.scdn.co/image/ab67","width":640}],"is_playable":true,"release_date_precision":"day"}`},
	{"album", "al2",
		`{"album_type":"album","artists":[` + rawArtist + `],"copyrights":[{"text":"(C) 2020","type":"C"}],"external_ids":{"upc":"0001"},"genres":[],"id":"al2","images":[],"label":"Dead Oceans","name":"Mordechai","release_date":"2020","release_date_precision":"year","total_tracks":10,"tracks":{"href":"https://api.spotify.com/v1/albums/al2/tracks","items":[],"total":10},"type":"album","uri":"spotify:album:al2"}`,
		`{"copyrights":[{"text":"(C) 2020","type":"C"}],"external_ids":{"upc":"0001"},"genres":[],"images":[],"label":"Dead Oceans","release_date_precision":"year","tracks":{"href":"https://api.spotify.com/v1/albums/al2/tracks","items":[],"total":10}}`},
	{"artist", "a1",
		`{"external_urls":{"spotify":"https://open.spotify.com/artist/a1"},"followers":{"href":null,"total":5},"genres":["funk"],"href":"https://api.spotify.com/v1/artists/a1","id":"a1","images":[],"name":"Khruangbin","popularity":70,"type":"artist","uri":"spotify:artist:a1"}`,
		`{"followers":{"href":null,"total":5},"images":[],"popularity":70}`},
	{"playlist", "p1",
		`{"collaborative":false,"description":"Slow &amp; warm","external_urls":{"spotify":"https://open.spotify.com/playlist/p1"},"href":"https://api.spotify.com/v1/playlists/p1","id":"p1","images":[],"items":{"href":"https://api.spotify.com/v1/playlists/p1/items","total":3},"name":"Sunday Slow","owner":{"display_name":"Me & You","external_urls":{"spotify":"https://open.spotify.com/user/me"},"href":"https://api.spotify.com/v1/users/me","id":"me","type":"user","uri":"spotify:user:me"},"primary_color":null,"public":false,"snapshot_id":"snapA","type":"playlist","uri":"spotify:playlist:p1"}`,
		`{"images":[],"owner":{"display_name":"Me & You"},"primary_color":null,"snapshot_id":"snapA"}`},
}

var rawTables = map[string]string{"track": "tracks", "album": "albums", "artist": "artists", "playlist": "playlists"}

func decodeAs[T any](t *testing.T, s string) *T {
	t.Helper()
	var v T
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		t.Fatal(err)
	}
	return &v
}

func sameJSON(t *testing.T, label, got, want string) {
	t.Helper()
	var g, w any
	if err := json.Unmarshal([]byte(got), &g); err != nil {
		t.Fatalf("%s: stored raw is not JSON: %q", label, got)
	}
	json.Unmarshal([]byte(want), &w)
	if !reflect.DeepEqual(g, w) {
		t.Errorf("%s raw:\n got %s\nwant %s", label, got, want)
	}
}

func storedRaw(t *testing.T, db *sql.DB, kind, id string) string {
	t.Helper()
	var raw string
	if err := db.QueryRow(`SELECT raw FROM `+rawTables[kind]+` WHERE id = ?`, id).Scan(&raw); err != nil {
		t.Fatalf("%s %s: %v", kind, id, err)
	}
	return raw
}

func TestNewRowsStoreTrimmedRaw(t *testing.T) {
	ctx := context.Background()
	db, err := Open(filepath.Join(t.TempDir(), "spindle.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	// The full album second, as a saved album: its raw replaces the
	// simplified one stored with the track.
	for _, c := range rawCases {
		switch c.kind {
		case "track":
			err = UpsertTrack(ctx, db, decodeAs[spotify.Track](t, c.in))
		case "album":
			err = UpsertAlbum(ctx, db, decodeAs[spotify.Album](t, c.in))
		case "artist":
			err = UpsertArtist(ctx, db, decodeAs[spotify.Artist](t, c.in))
		case "playlist":
			err = UpsertPlaylist(ctx, db, decodeAs[spotify.Playlist](t, c.in))
		}
		if err != nil {
			t.Fatalf("%s %s: %v", c.kind, c.id, err)
		}
	}
	for _, c := range rawCases {
		sameJSON(t, c.kind+" "+c.id, storedRaw(t, db.DB, c.kind, c.id), c.want)
	}
	var album, artists int
	db.QueryRow(`SELECT count(*) FROM tracks WHERE id = 't1' AND album_id = 'al1'`).Scan(&album)
	db.QueryRow(`SELECT count(*) FROM track_artists WHERE track_id = 't1' AND artist_id = 'a1'`).Scan(&artists)
	if album != 1 || artists != 1 {
		t.Fatal("the track's album or artist link is missing")
	}
	if raw := storedRaw(t, db.DB, "playlist", "p1"); strings.Contains(raw, `\u0026`) {
		t.Fatalf("& escaped in raw: %s", raw)
	}
}

// openAt creates a database at schema version v, as an older spindle left it.
func openAt(t *testing.T, path string, v int) (*sql.DB, []migration) {
	t.Helper()
	db, err := sql.Open("sqlite", dsn(path, "_pragma=foreign_keys(1)&_pragma=journal_mode(wal)&_pragma=busy_timeout(5000)"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	ms, err := migrations()
	if err != nil {
		t.Fatal(err)
	}
	if err := migrateWith(context.Background(), db, ms[:v]); err != nil {
		t.Fatal(err)
	}
	return db, ms
}

func TestMigrationTrimsLegacyRaw(t *testing.T) {
	ctx := context.Background()
	db, ms := openAt(t, filepath.Join(t.TempDir(), "old.db"), 7)
	for _, c := range rawCases {
		var err error
		switch c.kind {
		case "album":
			_, err = db.Exec(`INSERT INTO albums (id, name, is_full, raw, fetched_at) VALUES (?, 'x', 0, ?, 'now')`, c.id, c.in)
		case "artist":
			_, err = db.Exec(`INSERT INTO artists (id, name, raw, fetched_at) VALUES (?, 'x', ?, 'now')`, c.id, c.in)
		case "playlist":
			_, err = db.Exec(`INSERT INTO playlists (id, name, owner_id, raw) VALUES (?, 'x', 'me', ?)`, c.id, c.in)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range rawCases {
		if c.kind != "track" {
			continue
		}
		albumID := decodeAs[spotify.Track](t, c.in).Album.ID
		if _, err := db.Exec(`INSERT INTO tracks (id, name, album_id, raw, fetched_at) VALUES (?, 'x', ?, ?, 'now')`, c.id, nullString(albumID), c.in); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`INSERT INTO tracks (id, name, raw, fetched_at) VALUES ('bad', 'x', 'not json', 'now')`); err != nil {
		t.Fatal(err)
	}
	if err := migrateWith(ctx, db, ms); err != nil {
		t.Fatal(err)
	}
	var v int
	db.QueryRow(`PRAGMA user_version`).Scan(&v)
	if v != len(ms) || len(ms) < 8 {
		t.Fatalf("user_version = %d after migrating, want %d", v, len(ms))
	}
	for _, c := range rawCases {
		sameJSON(t, "migrated "+c.kind+" "+c.id, storedRaw(t, db, c.kind, c.id), c.want)
	}
	if raw := storedRaw(t, db, "track", "bad"); raw != "not json" {
		t.Fatalf("invalid raw changed to %q", raw)
	}
}

func TestCompactAfterTrimming(t *testing.T) {
	db, ms := openAt(t, filepath.Join(t.TempDir(), "old.db"), 7)
	if _, err := db.Exec(`INSERT INTO albums (id, name, is_full, raw, fetched_at) VALUES ('al1', 'x', 0, ?, 'now')`, rawAlbum); err != nil {
		t.Fatal(err)
	}
	padded := strings.Replace(rawAlbum, `"is_playable"`, `"padding":"`+strings.Repeat("x", 2000)+`","is_playable"`, 1)
	tx, _ := db.Begin()
	for i := range 2000 {
		raw := `{"album":` + padded + `,"id":"t` + fmt.Sprint(i) + `","name":"Song","type":"track"}`
		if _, err := tx.Exec(`INSERT INTO tracks (id, name, album_id, raw, fetched_at) VALUES (?, 'x', 'al1', ?, 'now')`, fmt.Sprint("t", i), raw); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := migrateWith(context.Background(), db, ms); err != nil {
		t.Fatal(err)
	}
	pages := func() (n, free int) {
		db.QueryRow(`PRAGMA page_count`).Scan(&n)
		db.QueryRow(`PRAGMA freelist_count`).Scan(&free)
		return
	}
	before, _ := pages()
	compact(db)
	after, free := pages()
	if free != 0 || after > before/4 {
		t.Fatalf("after compacting: %d pages (%d free), was %d", after, free, before)
	}
	var pending int
	db.QueryRow(`SELECT count(*) FROM sync_state WHERE key = 'compact.pending'`).Scan(&pending)
	if pending != 0 {
		t.Fatal("compact.pending left after compacting")
	}
}
