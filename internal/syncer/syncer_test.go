package syncer_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/michaelyang12/spindle/internal/fakespotify"
	"github.com/michaelyang12/spindle/internal/spotify"
	"github.com/michaelyang12/spindle/internal/store"
	"github.com/michaelyang12/spindle/internal/syncer"
)

type env struct {
	fake *fakespotify.Server
	db   *store.DB
	s    *syncer.Syncer
}

func newEnv(t *testing.T) *env {
	t.Helper()
	fake := fakespotify.New()
	t.Cleanup(fake.Close)
	dir := t.TempDir()
	tokPath := filepath.Join(dir, "token.json")
	if err := spotify.SaveToken(tokPath, &spotify.Token{AccessToken: "access-0", RefreshToken: "refresh-0", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(filepath.Join(dir, "spindle.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	client := &spotify.Client{
		BaseURL: fake.APIURL(),
		Tokens:  &spotify.TokenStore{Path: tokPath, Auth: &spotify.Auth{ClientID: "c", AccountsURL: fake.AccountsURL()}},
		Sleep:   func(context.Context, time.Duration) error { return nil },
	}
	return &env{fake: fake, db: db, s: &syncer.Syncer{DB: db, API: client, ArtistLookups: 100}}
}

func (e *env) run(t *testing.T, steps ...string) []syncer.StepResult {
	t.Helper()
	res, err := e.s.Run(context.Background(), steps)
	if err != nil {
		t.Fatalf("sync %v: %v", steps, err)
	}
	return res
}

func (e *env) count(t *testing.T, query string, args ...any) int {
	t.Helper()
	var n int
	if err := e.db.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

func savedAt(i int) string {
	return time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC).Add(-time.Duration(i) * time.Hour).Format(time.RFC3339)
}

func TestLibraryInitialThenIncremental(t *testing.T) {
	e := newEnv(t)
	ids := e.fake.AddSynthTracks(120)
	for i, id := range ids {
		e.fake.SavedTracks = append(e.fake.SavedTracks, fakespotify.Saved{ID: id, AddedAt: savedAt(i + 1)})
	}
	e.fake.SavedAlbums = []fakespotify.Saved{{ID: fakespotify.AlbumPromises, AddedAt: savedAt(1)}}
	e.fake.Followed = []string{fakespotify.ArtistBonobo, fakespotify.ArtistLeon}

	res := e.run(t, "library")
	if c := res[0].Counts; c["tracks"] != 120 || c["tracks_added"] != 120 || c["albums"] != 1 || c["followed"] != 2 {
		t.Fatalf("counts = %v", c)
	}
	if got := e.fake.CountRequests("GET /v1/me/tracks"); got != 3 {
		t.Fatalf("saved-track pages = %d, want 3", got)
	}
	if n := e.count(t, `SELECT count(*) FROM saved_tracks`); n != 120 {
		t.Fatalf("saved_tracks = %d", n)
	}
	if n := e.count(t, `SELECT count(*) FROM albums WHERE id = ? AND is_full = 1`, fakespotify.AlbumPromises); n != 1 {
		t.Fatal("saved album not stored as full")
	}

	// Save one more track: an incremental run reads one page and adds it.
	e.fake.Lock()
	e.fake.SavedTracks = append([]fakespotify.Saved{{ID: fakespotify.TrackKerala, AddedAt: "2026-11-30T12:00:00Z"}}, e.fake.SavedTracks...)
	before := len(e.fake.Requests)
	e.fake.Unlock()
	res = e.run(t, "library")
	if c := res[0].Counts; c["tracks_added"] != 1 || c["tracks"] != 121 || c["tracks_removed"] != 0 {
		t.Fatalf("incremental counts = %v", c)
	}
	var pages int
	for _, r := range e.fake.RequestLog()[before:] {
		if strings.HasPrefix(r, "GET /v1/me/tracks") {
			pages++
		}
	}
	if pages != 1 {
		t.Fatalf("incremental read %d pages, want 1", pages)
	}
}

func TestLibraryRemovalFallsBackToFullPass(t *testing.T) {
	e := newEnv(t)
	e.fake.SavedTracks = []fakespotify.Saved{
		{ID: fakespotify.TrackMaria, AddedAt: savedAt(1)},
		{ID: fakespotify.TrackKerala, AddedAt: savedAt(2)},
		{ID: fakespotify.TrackComing, AddedAt: savedAt(3)},
	}
	e.fake.Followed = []string{fakespotify.ArtistBonobo, fakespotify.ArtistLeon}
	e.run(t, "library")

	e.fake.Lock()
	e.fake.SavedTracks = append(e.fake.SavedTracks[:1], e.fake.SavedTracks[2:]...)
	e.fake.Followed = []string{fakespotify.ArtistLeon}
	e.fake.Unlock()
	res := e.run(t, "library")
	if c := res[0].Counts; c["tracks_removed"] != 1 || c["tracks"] != 2 || c["followed_removed"] != 1 {
		t.Fatalf("counts = %v", c)
	}
	if n := e.count(t, `SELECT count(*) FROM saved_tracks WHERE track_id = ?`, fakespotify.TrackKerala); n != 0 {
		t.Fatal("unsaved track still saved")
	}
	if n := e.count(t, `SELECT count(*) FROM tracks WHERE id = ?`, fakespotify.TrackKerala); n != 1 {
		t.Fatal("track row should survive unsaving")
	}
}

func TestResaveUpdatesAddedAt(t *testing.T) {
	e := newEnv(t)
	e.fake.SavedTracks = []fakespotify.Saved{{ID: fakespotify.TrackMaria, AddedAt: savedAt(5)}}
	e.run(t, "library")
	e.fake.Lock()
	e.fake.SavedTracks = []fakespotify.Saved{{ID: fakespotify.TrackMaria, AddedAt: "2026-11-30T00:00:00Z"}}
	e.fake.Unlock()
	e.run(t, "library")
	if n := e.count(t, `SELECT count(*) FROM saved_tracks WHERE added_at = '2026-11-30T00:00:00Z'`); n != 1 {
		t.Fatal("added_at not updated")
	}
}

func TestFollowedCursorPaging(t *testing.T) {
	e := newEnv(t)
	ids := e.fake.AddSynthTracks(70)
	for _, id := range ids {
		e.fake.Followed = append(e.fake.Followed, fakespotify.SynthArtistID(id))
	}
	res := e.run(t, "library")
	if c := res[0].Counts; c["followed"] != 70 {
		t.Fatalf("counts = %v", c)
	}
	if got := e.fake.CountRequests("GET /v1/me/following"); got != 2 {
		t.Fatalf("following pages = %d", got)
	}
	// Followed artists arrive as full objects, so no per-ID lookups are needed.
	if got := e.fake.CountRequests("GET /v1/artists/"); got != 0 {
		t.Fatalf("artist lookups = %d", got)
	}
}

func TestArtistLookupsOnlyForUnseenAndBudgeted(t *testing.T) {
	e := newEnv(t)
	e.fake.SavedTracks = []fakespotify.Saved{
		{ID: fakespotify.TrackPromises, AddedAt: savedAt(1)}, // Floating Points + Pharoah Sanders
		{ID: fakespotify.TrackTexasSun, AddedAt: savedAt(2)}, // Khruangbin + Leon Bridges
	}
	e.fake.Followed = []string{fakespotify.ArtistLeon}
	e.fake.ArtistGenresEmpty = true
	e.s.ArtistLookups = 2
	res := e.run(t, "library")
	// Leon Bridges is followed (full object already); 3 others need lookups, budget 2.
	if c := res[0].Counts; c["artist_lookups"] != 2 || c["artists_pending"] != 1 {
		t.Fatalf("counts = %v", c)
	}
	res = e.run(t, "library")
	if c := res[0].Counts; c["artist_lookups"] != 1 || c["artists_pending"] != 0 {
		t.Fatalf("second run counts = %v", c)
	}
	res = e.run(t, "library")
	if c := res[0].Counts; c["artist_lookups"] != 0 {
		t.Fatalf("third run counts = %v", c)
	}
	if n := e.count(t, `SELECT count(*) FROM artists WHERE fetched_at IS NOT NULL AND genres = '[]'`); n != 4 {
		t.Fatalf("artists with empty genres = %d", n)
	}
}

func TestArtistLookup404MarksFetched(t *testing.T) {
	e := newEnv(t)
	e.fake.SavedTracks = []fakespotify.Saved{{ID: fakespotify.TrackKerala, AddedAt: savedAt(1)}}
	delete(e.fake.Artists, fakespotify.ArtistBonobo)
	res := e.run(t, "library")
	if c := res[0].Counts; c["artist_lookups"] != 1 || c["artists_pending"] != 0 {
		t.Fatalf("counts = %v", c)
	}
	e.run(t, "library")
	if got := e.fake.CountRequests("GET /v1/artists/"); got != 1 {
		t.Fatalf("missing artist looked up %d times", got)
	}
}

func playlistsFixture() []*fakespotify.Playlist {
	return []*fakespotify.Playlist{
		{ID: "6aWdjOr3Bf3yLeNhHnXmV1", Name: "Sunday Slow", OwnerID: fakespotify.MeID, Snapshot: "snapA", Items: []fakespotify.Item{
			{URI: spotify.TrackURI(fakespotify.TrackMaria), AddedAt: "2026-10-01T00:00:00Z", AddedBy: fakespotify.MeID},
			{URI: spotify.TrackURI(fakespotify.TrackKerala), AddedAt: "2026-10-02T00:00:00Z", AddedBy: fakespotify.MeID},
			{URI: fakespotify.EpisodeURI, AddedAt: "2026-10-03T00:00:00Z", AddedBy: fakespotify.MeID},
			{URI: fakespotify.LocalURI, AddedAt: "2026-10-04T00:00:00Z", AddedBy: fakespotify.MeID},
		}},
		{ID: "37i9dQZF1DXcBWIGoYBM5M", Name: "Today's Top Hits", OwnerID: "spotify", Snapshot: "snapX", Items: []fakespotify.Item{
			{URI: spotify.TrackURI(fakespotify.TrackComing)},
		}},
	}
}

func TestPlaylistsOwnedOnlyWithSnapshots(t *testing.T) {
	e := newEnv(t)
	e.fake.Playlists = playlistsFixture()
	res := e.run(t, "playlists")
	if c := res[0].Counts; c["playlists"] != 1 || c["playlists_updated"] != 1 {
		t.Fatalf("counts = %v", c)
	}
	if e.fake.CountRequests("GET /v1/playlists/37i9dQZF1DXcBWIGoYBM5M") != 0 {
		t.Fatal("followed playlist items were requested")
	}
	if n := e.count(t, `SELECT count(*) FROM playlists`); n != 1 {
		t.Fatalf("playlists stored = %d", n)
	}
	if n := e.count(t, `SELECT count(*) FROM playlist_current WHERE track_id IS NULL`); n != 2 {
		t.Fatalf("episode/local rows = %d", n)
	}
	if n := e.count(t, `SELECT count(*) FROM playlist_current WHERE is_local = 1 AND uri = ?`, fakespotify.LocalURI); n != 1 {
		t.Fatal("local file not flagged")
	}
	if v, _ := e.db.GetState(context.Background(), "me.id"); v != fakespotify.MeID {
		t.Fatalf("me.id = %q", v)
	}

	// Unchanged snapshot: no item requests.
	before := e.fake.CountRequests("GET /v1/playlists/")
	res = e.run(t, "playlists")
	if res[0].Counts["playlists_updated"] != 0 || e.fake.CountRequests("GET /v1/playlists/") != before {
		t.Fatalf("unchanged playlist re-read: %v", res[0].Counts)
	}

	// Changed snapshot: new snapshot stored, old one kept for undo.
	e.fake.Lock()
	p := e.fake.Playlist("6aWdjOr3Bf3yLeNhHnXmV1")
	p.Items = p.Items[:1]
	p.Snapshot = "snapB"
	e.fake.Unlock()
	e.run(t, "playlists")
	if n := e.count(t, `SELECT count(*) FROM playlist_snapshots WHERE playlist_id = '6aWdjOr3Bf3yLeNhHnXmV1'`); n != 2 {
		t.Fatalf("snapshots = %d", n)
	}
	if n := e.count(t, `SELECT count(*) FROM playlist_current`); n != 1 {
		t.Fatalf("current items = %d", n)
	}
	if n := e.count(t, `SELECT count(*) FROM playlist_items WHERE snapshot_id = 'snapA'`); n != 4 {
		t.Fatalf("old snapshot items = %d", n)
	}

	// Deleted playlist is flagged, history kept.
	e.fake.Lock()
	e.fake.Playlists = e.fake.Playlists[1:]
	e.fake.Unlock()
	res = e.run(t, "playlists")
	if res[0].Counts["playlists_removed"] != 1 {
		t.Fatalf("counts = %v", res[0].Counts)
	}
	if n := e.count(t, `SELECT count(*) FROM playlist_current`); n != 0 {
		t.Fatal("removed playlist still current")
	}
	if n := e.count(t, `SELECT count(*) FROM playlist_items`); n != 5 {
		t.Fatalf("history lost: %d items", n)
	}
}

func TestPlaylistItemsPaginate(t *testing.T) {
	e := newEnv(t)
	ids := e.fake.AddSynthTracks(120)
	p := &fakespotify.Playlist{ID: "4bigPlaylist0000000000", Name: "Big", OwnerID: fakespotify.MeID, Snapshot: "s1"}
	for _, id := range ids {
		p.Items = append(p.Items, fakespotify.Item{URI: spotify.TrackURI(id), AddedAt: "2026-01-01T00:00:00Z"})
	}
	e.fake.Playlists = []*fakespotify.Playlist{p}
	e.run(t, "playlists")
	if n := e.count(t, `SELECT count(*) FROM playlist_current`); n != 120 {
		t.Fatalf("items = %d", n)
	}
	if n := e.count(t, `SELECT max(position) FROM playlist_current`); n != 119 {
		t.Fatalf("max position = %d", n)
	}
	if got := e.fake.CountRequests("GET /v1/playlists/4bigPlaylist0000000000/items"); got != 3 {
		t.Fatalf("item pages = %d", got)
	}
}

func TestQuotaStopsRunAndIsRecorded(t *testing.T) {
	e := newEnv(t)
	e.fake.Queue("GET", "/v1/me/tracks", fakespotify.Response{Status: 429, Body: string(fakespotify.Fixture("error_429_quota.json"))})
	res, err := e.s.Run(context.Background(), []string{"library", "playlists"})
	var rl *spotify.RateLimitError
	if !errors.As(err, &rl) || !rl.Quota {
		t.Fatalf("err = %v", err)
	}
	if len(res) != 1 || res[0].Error == "" {
		t.Fatalf("results = %+v", res)
	}
	v, _ := e.db.GetState(context.Background(), "step.library.last_run")
	if !strings.Contains(v, "quota") {
		t.Fatalf("last_run = %s", v)
	}
	if ok, _ := e.db.GetState(context.Background(), "step.library.ok_at"); ok != "" {
		t.Fatal("failed step marked ok")
	}
}

func TestValidateSteps(t *testing.T) {
	got, err := syncer.ValidateSteps([]string{"playlists,library", "library"})
	if err != nil || fmt.Sprint(got) != "[library playlists]" {
		t.Fatalf("got %v %v", got, err)
	}
	if _, err := syncer.ValidateSteps([]string{"bogus"}); err == nil {
		t.Fatal("bogus step accepted")
	}
}
