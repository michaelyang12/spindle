package store_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/michaelyang12/spindle/internal/contract"
	"github.com/michaelyang12/spindle/internal/fakespotify"
	"github.com/michaelyang12/spindle/internal/spotify"
	"github.com/michaelyang12/spindle/internal/store"
)

func openTemp(t *testing.T) *store.DB {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "spindle.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func fixtureTracks(t *testing.T) map[string]*spotify.Track {
	t.Helper()
	var list []spotify.Track
	if err := json.Unmarshal(fakespotify.Fixture("tracks.json"), &list); err != nil {
		t.Fatal(err)
	}
	out := map[string]*spotify.Track{}
	for i := range list {
		out[list[i].ID] = &list[i]
	}
	return out
}

func seed(t *testing.T, db *store.DB) {
	t.Helper()
	ctx := context.Background()
	tracks := fixtureTracks(t)
	err := db.Tx(ctx, func(tx *sql.Tx) error {
		for _, tr := range tracks {
			if err := store.UpsertTrack(ctx, tx, tr); err != nil {
				return err
			}
		}
		return store.SetSaved(ctx, tx, store.SavedTracksKind, fakespotify.TrackTexasSun, "2026-11-01T00:00:00Z")
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestMigrationsAreIdempotentAndConcurrent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "spindle.db")
	var wg sync.WaitGroup
	errs := make([]error, 4)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			db, err := store.Open(path)
			if err == nil {
				db.Close()
			}
			errs[i] = err
		}()
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	db, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var v int
	db.QueryRow(`PRAGMA user_version`).Scan(&v)
	if v != store.SchemaVersion() {
		t.Fatalf("user_version = %d, want %d", v, store.SchemaVersion())
	}
	var mode string
	db.QueryRow(`PRAGMA journal_mode`).Scan(&mode)
	if mode != "wal" {
		t.Fatalf("journal_mode = %s", mode)
	}
	var fk int
	db.QueryRow(`PRAGMA foreign_keys`).Scan(&fk)
	if fk != 1 {
		t.Fatal("foreign keys off")
	}
}

func TestWritersWaitForEachOther(t *testing.T) {
	path := filepath.Join(t.TempDir(), "spindle.db")
	a, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	b, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	ctx := context.Background()
	held := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- a.Tx(ctx, func(tx *sql.Tx) error {
			if err := store.SetState(ctx, tx, "k", "a"); err != nil {
				return err
			}
			close(held)
			time.Sleep(300 * time.Millisecond)
			return nil
		})
	}()
	<-held
	// A reader is never blocked by the writer under WAL.
	if _, err := b.GetState(ctx, "k"); err != nil {
		t.Fatalf("read during write: %v", err)
	}
	if err := b.Tx(ctx, func(tx *sql.Tx) error { return store.SetState(ctx, tx, "k", "b") }); err != nil {
		t.Fatalf("second writer: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if v, _ := a.GetState(ctx, "k"); v != "b" {
		t.Fatalf("k = %q", v)
	}
}

func TestReadOnlyRejectsWrites(t *testing.T) {
	db := openTemp(t)
	ro, err := store.OpenReadOnly(db.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	if _, err := ro.Exec(`INSERT INTO sync_state VALUES ('x', 'y', 'z')`); err == nil {
		t.Fatal("write through read-only connection succeeded")
	}
	if _, err := ro.Exec(`DELETE FROM tracks`); err == nil {
		t.Fatal("delete through read-only connection succeeded")
	}
	if _, err := store.OpenReadOnly(filepath.Join(t.TempDir(), "missing.db")); !errors.Is(err, store.ErrNoDatabase) {
		t.Fatalf("err = %v", err)
	}
}

func TestSimplifiedAlbumDoesNotOverwriteFull(t *testing.T) {
	db := openTemp(t)
	ctx := context.Background()
	var albums []spotify.Album
	json.Unmarshal(fakespotify.Fixture("albums.json"), &albums)
	var full *spotify.Album
	for i := range albums {
		if albums[i].ID == fakespotify.AlbumConTodo {
			full = &albums[i]
		}
	}
	if err := store.UpsertAlbum(ctx, db, full); err != nil {
		t.Fatal(err)
	}
	tr := fixtureTracks(t)[fakespotify.TrackMaria]
	if err := store.UpsertTrack(ctx, db, tr); err != nil {
		t.Fatal(err)
	}
	var raw string
	var isFull int
	db.QueryRow(`SELECT raw, is_full FROM albums WHERE id = ?`, fakespotify.AlbumConTodo).Scan(&raw, &isFull)
	if isFull != 1 || !strings.Contains(raw, `"copyrights"`) {
		t.Fatalf("full album downgraded: is_full=%d", isFull)
	}
}

func TestResolveTrack(t *testing.T) {
	db := openTemp(t)
	seed(t, db)
	ctx := context.Background()
	cases := map[string]string{
		fakespotify.TrackKerala:                                                         fakespotify.TrackKerala,
		"spotify:track:" + fakespotify.TrackKerala:                                      fakespotify.TrackKerala,
		"https://open.spotify.com/track/" + fakespotify.TrackKerala:                     fakespotify.TrackKerala,
		"https://open.spotify.com/intl-de/track/" + fakespotify.TrackKerala + "?si=abc": fakespotify.TrackKerala,
		"kerala":                                  fakespotify.TrackKerala,
		"Bonobo - Kerala":                         fakespotify.TrackKerala,
		"leon bridges - texas sun":                fakespotify.TrackTexasSun,
		"Promises - Movement 1":                   fakespotify.TrackPromises,
		"Floating Points - Promises - Movement 1": fakespotify.TrackPromises,
		"MARIA TAMBIÉN":                           fakespotify.TrackMaria,
		"khruangbin - maría también":              fakespotify.TrackMaria,
		"khruangbin - zzz":                        "",
		// Words that only start the title are prefix matches, which never
		// resolve (docs/contract/matching.md#the-acceptance-rule).
		"Khruangbin - Maria":           "",
		"Floating Points - Movement 1": "",
	}
	for ref, want := range cases {
		got, err := store.ResolveTrack(ctx, db, ref)
		if want == "" {
			if err == nil {
				t.Errorf("ResolveTrack(%q) = %q, want no match", ref, got)
			}
			continue
		}
		if err != nil || got != want {
			t.Errorf("ResolveTrack(%q) = %q, %v; want %q", ref, got, err, want)
		}
	}
	// A prefix match is listed but does not resolve.
	_, err := store.ResolveTrack(ctx, db, "Khruangbin - Maria")
	var nf *store.NotFoundError
	if !errors.As(err, &nf) || nf.Match.Status != "none" || nf.Match.Candidates.Total != 1 || nf.Match.Candidates.Items[0].MatchType != "prefix" {
		t.Fatalf("prefix-only err = %v %+v", err, nf)
	}
	if _, err = store.ResolveTrack(ctx, db, "no such song"); !errors.As(err, &nf) || nf.Match.Candidates.Total != 0 {
		t.Fatalf("not found err = %v", err)
	}
	var km *store.KindMismatchError
	if _, err := store.ResolveTrack(ctx, db, "spotify:album:"+fakespotify.AlbumConTodo); !errors.As(err, &km) || km.Got != "album" || km.Expected != "track" {
		t.Fatalf("album URI resolved as track: %v", err)
	}
	// Two playlists with one name are ambiguous; the triggers keep the
	// match keys of new rows.
	for _, id := range []string{"0Dup000000000000000001", "0Dup000000000000000002"} {
		if _, err := db.Exec(`INSERT INTO playlists (id, name, owner_id) VALUES (?, 'Dúp Mix', 'me')`, id); err != nil {
			t.Fatal(err)
		}
	}
	_, err = store.ResolvePlaylist(ctx, db, "dup mix")
	var amb *store.AmbiguousError
	if !errors.As(err, &amb) || len(amb.Candidates) != 2 || amb.Match.Status != "ambiguous" {
		t.Fatalf("ambiguous err = %v", err)
	}
	if _, err := db.Exec(`UPDATE playlists SET name = 'Other Mix' WHERE id = '0Dup000000000000000002'`); err != nil {
		t.Fatal(err)
	}
	if id, err := store.ResolvePlaylist(ctx, db, "DUP MIX"); err != nil || id != "0Dup000000000000000001" {
		t.Fatalf("after rename: %q %v", id, err)
	}
	if _, err := store.ResolveTrack(ctx, db, "50%"); !errors.As(err, &nf) {
		t.Fatalf("LIKE wildcard not escaped: %v", err)
	}
}

func TestShowTrackAndArtist(t *testing.T) {
	db := openTemp(t)
	seed(t, db)
	ctx := context.Background()
	tr, err := store.ShowTrack(ctx, db, fakespotify.TrackTexasSun, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(tr.Artists) != 2 || tr.Artists[0].Name != "Khruangbin" || tr.Artists[1].Name != "Leon Bridges" || tr.SavedAt == nil {
		t.Fatalf("track = %+v", tr)
	}
	ar, err := store.ShowArtist(ctx, db, fakespotify.ArtistKhruangbin, 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	if ar.Tracks.Total != 4 || ar.SavedTrackCount != 1 || len(ar.Tracks.Items) != 4 || ar.Tracks.Items[0].Track.ID != fakespotify.TrackTexasSun {
		t.Fatalf("artist = %+v", ar)
	}
	if len(ar.Genres) != 0 {
		t.Fatalf("simplified artist should have no genres yet: %v", ar.Genres)
	}
}

func TestDescribeCoversAllTables(t *testing.T) {
	db := openTemp(t)
	tables, err := store.Describe(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]contract.SchemaTable{}
	for _, tb := range tables {
		if tb.Description == nil || *tb.Description == "" {
			t.Errorf("%s has no description", tb.Name)
		}
		if len(tb.Columns) == 0 {
			t.Errorf("%s has no columns", tb.Name)
		}
		byName[tb.Name] = tb
	}
	items := byName["playlist_items"]
	if !slices.Equal(items.PrimaryKey, []string{"playlist_id", "position"}) {
		t.Errorf("playlist_items primary key = %v", items.PrimaryKey)
	}
	for _, c := range items.Columns {
		if c.Name == "track_id" && (c.References == nil || *c.References != contract.ColumnRef{Table: "tracks", Column: "id"}) {
			t.Errorf("playlist_items.track_id references %+v", c.References)
		}
	}
	if v := byName["track_affinity"]; v.Kind != "view" || len(v.PrimaryKey) != 0 || v.PrimaryKey == nil {
		t.Errorf("track_affinity = %+v", v)
	}
}
