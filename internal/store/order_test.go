package store_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/michaelyang12/spindle/internal/contract"
	"github.com/michaelyang12/spindle/internal/store"
)

// seedTies stores rows that tie on every sort key but their IDs, inserted
// in reverse ID order so that storage order is the opposite of the expected
// order: three tracks named "Sun" on one album slot, saved in the same
// second and played once each; two artists named "Caribou" with two liked
// tracks each; two playlists named "Mix" holding one old item each.
func seedTies(t *testing.T, db *store.DB) {
	t.Helper()
	exec(t, db, `INSERT INTO artists (id, name) VALUES ('ar_b', 'Caribou'), ('ar_a', 'Caribou')`)
	exec(t, db, `INSERT INTO albums (id, name, raw, fetched_at) VALUES ('al1', 'Our Love', '{}', 'x')`)
	exec(t, db, `INSERT INTO tracks (id, name, album_id, disc_number, track_number, duration_ms, raw, fetched_at) VALUES
		('tz', 'Sun', 'al1', 1, 1, 1000, '{}', 'x'), ('ty', 'Sun', 'al1', 1, 1, 1000, '{}', 'x'), ('tx', 'Sun', 'al1', 1, 1, 1000, '{}', 'x')`)
	exec(t, db, `INSERT INTO track_artists (track_id, position, artist_id) VALUES
		('tz', 0, 'ar_b'), ('ty', 0, 'ar_a'), ('tx', 0, 'ar_a'), ('tx', 1, 'ar_b')`)
	exec(t, db, `INSERT INTO saved_tracks (track_id, added_at) VALUES
		('tz', '2024-05-01T10:00:00Z'), ('ty', '2024-05-01T10:00:00Z'), ('tx', '2024-05-01T10:00:00Z')`)
	played := time.Now().UTC().Add(-time.Hour).Format(store.MilliTime)
	exec(t, db, `INSERT INTO plays (played_at, track_id) VALUES (?1, 'tz'), (?1, 'ty'), (?1, 'tx')`, played)
	exec(t, db, `INSERT INTO playlists (id, name, owner_id, snapshot_id) VALUES ('pz', 'Mix', 'me', 's'), ('pa', 'Mix', 'me', 's')`)
	exec(t, db, `INSERT INTO playlist_items (playlist_id, position, uri, track_id, added_at) VALUES
		('pz', 0, 'spotify:track:tz', 'tz', '2020-01-01T00:00:00Z'), ('pa', 0, 'spotify:track:tz', 'tz', '2020-01-01T00:00:00Z')`)
}

// idsOf maps list items to their IDs.
func idsOf[T any](items []T, id func(T) string) []string {
	ids := make([]string, 0, len(items))
	for _, it := range items {
		ids = append(ids, id(it))
	}
	return ids
}

func wantIDs(t *testing.T, label string, got, want []string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s = %v, want %v", label, got, want)
	}
}

func TestListsBreakTiesByID(t *testing.T) {
	db := openTemp(t)
	seedTies(t, db)
	ctx := context.Background()

	p, err := store.BuildProfile(ctx, db, store.ProfileOptions{Paging: store.Paging{Limit: 10}, AsOf: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	wantIDs(t, "recent_saves", idsOf(p.RecentSaves.Items, func(s store.SavedTrack) string { return s.Track.ID }), []string{"tx", "ty", "tz"})
	wantIDs(t, "on_repeat", idsOf(p.OnRepeat.Items, func(s store.PlayedTrack) string { return s.Track.ID }), []string{"tx", "ty", "tz"})
	wantIDs(t, "most_liked_artists", idsOf(p.MostLikedArtists.Items, func(a store.LikedArtist) string { return a.Artist.ID }), []string{"ar_a", "ar_b"})
	wantIDs(t, "playlists_by_size", idsOf(p.PlaylistsBySize.Items, func(r contract.PlaylistRef) string { return r.ID }), []string{"pa", "pz"})
	// tz sits in two playlists; tx and ty tie on score and name.
	wantIDs(t, "top_affinity", idsOf(p.TopAffinity.Items, func(a store.AffinityTrack) string { return a.Track.ID }), []string{"tz", "tx", "ty"})

	a, err := store.BuildAudit(ctx, db, store.AuditOptions{StaleDays: 30, AsOf: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	var orphans, stale []string
	for _, u := range a.Unplaylisted.Items {
		orphans = append(orphans, u.Track.ID)
	}
	for _, s := range a.Stale.Items {
		stale = append(stale, s.Playlist.ID)
	}
	wantIDs(t, "audit unplaylisted", orphans, []string{"tx", "ty"})
	wantIDs(t, "audit stale", stale, []string{"pa", "pz"})

	ar, err := store.ShowArtist(ctx, db, "ar_a", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, it := range ar.Tracks.Items {
		ids = append(ids, it.Track.ID)
	}
	wantIDs(t, "artist tracks", ids, []string{"tx", "ty"})
	al, err := store.ShowAlbum(ctx, db, "al1", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	ids = nil
	for _, it := range al.Tracks.Items {
		ids = append(ids, it.Track.ID)
	}
	wantIDs(t, "album tracks", ids, []string{"tx", "ty", "tz"})
	tr, err := store.ShowTrack(ctx, db, "tz", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	var pls []string
	for _, r := range tr.Playlists.Items {
		pls = append(pls, r.Playlist.ID)
	}
	wantIDs(t, "track playlists", pls, []string{"pa", "pz"})
}
