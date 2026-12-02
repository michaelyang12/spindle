package syncer_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/michaelyang12/spindle/internal/fakelastfm"
	"github.com/michaelyang12/spindle/internal/fakespotify"
	"github.com/michaelyang12/spindle/internal/lastfm"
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
	return &env{fake: fake, db: db, s: &syncer.Syncer{DB: db, API: client, ArtistLookups: 100, ForceArtistLookups: true, Explicit: true}}
}

// backedOff reports the back-off blocking any of buckets, if one does.
func backedOff(t *testing.T, db *store.DB, buckets ...string) (syncer.Backoff, bool) {
	t.Helper()
	b, ok, err := syncer.BackedOff(context.Background(), db, buckets...)
	if err != nil {
		t.Fatal(err)
	}
	return b, ok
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

	// Changed snapshot: the new contents replace the stored ones.
	e.fake.Lock()
	p := e.fake.Playlist("6aWdjOr3Bf3yLeNhHnXmV1")
	p.Items = p.Items[:1]
	p.Snapshot = "snapB"
	e.fake.Unlock()
	e.run(t, "playlists")
	if n := e.count(t, `SELECT count(*) FROM playlist_current`); n != 1 {
		t.Fatalf("current items = %d", n)
	}
	if n := e.count(t, `SELECT count(*) FROM playlist_items`); n != 1 {
		t.Fatalf("stored items = %d, want only the current one", n)
	}
	if n := e.count(t, `SELECT count(*) FROM playlists WHERE snapshot_id = 'snapB'`); n != 1 {
		t.Fatal("snapshot_id not moved to snapB")
	}

	// Deleted playlist is flagged; its row and last stored items stay.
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
	if n := e.count(t, `SELECT count(*) FROM playlist_items`); n != 1 {
		t.Fatalf("removed playlist's last stored items = %d, want 1", n)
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

// A quota error stops only its bucket: the library step fails and is
// recorded, the playlists step still runs, and a later run skips only the
// library. A rate limit (no quota reason) stops every Spotify step.
func TestQuotaStopsItsBucketAndIsRecorded(t *testing.T) {
	e := newEnv(t)
	e.fake.Queue("GET", "/v1/me/tracks", fakespotify.Response{Status: 429, Body: string(fakespotify.Fixture("error_429_quota.json"))})
	res, err := e.s.Run(context.Background(), []string{"library", "playlists"})
	var rl *spotify.RateLimitError
	if !errors.As(err, &rl) || !rl.Quota || rl.Bucket != spotify.BucketLibrary {
		t.Fatalf("err = %v", err)
	}
	if len(res) != 2 || res[0].Error == "" || res[1].Error != "" || res[1].Skipped != "" {
		t.Fatalf("results = %+v", res)
	}
	// Named steps held back are an error; in a plain run they are not.
	res, err = e.s.Run(context.Background(), []string{"plays", "library", "playlists"})
	var be *syncer.BackedOffError
	if !errors.As(err, &be) || be.Step != "library" || res[0].Skipped != "" || !strings.Contains(res[1].Skipped, "not calling Spotify") || res[2].Skipped != "" {
		t.Fatalf("next run = %v %+v", err, res)
	}
	e.s.Explicit = false
	if res := e.run(t, "plays", "library"); res[1].Skipped == "" {
		t.Fatalf("plain run = %+v", res)
	}
	e.s.Explicit = true

	e.fake.Queue("GET", "/v1/me/player/recently-played", fakespotify.Response{Status: 429, Header: map[string]string{"Retry-After": "600"}, Body: `{"error":{"status":429,"message":"API rate limit exceeded"}}`})
	res, err = e.s.Run(context.Background(), []string{"plays", "playlists"})
	if !errors.As(err, &rl) || rl.Quota || len(res) != 1 {
		t.Fatalf("rate limit: err %v, results %+v", err, res)
	}
	if b, ok := backedOff(t, e.db, spotify.BucketTop); !ok || b.Bucket != "" {
		t.Fatalf("a rate limit does not block every bucket: %+v %v", b, ok)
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

func (e *env) savedSet(t *testing.T) map[string]bool {
	t.Helper()
	rows, err := e.db.Query(`SELECT track_id FROM saved_tracks`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var id string
		rows.Scan(&id)
		out[id] = true
	}
	return out
}

func (e *env) requestsSince(n int, prefix string) []string {
	var out []string
	for _, r := range e.fake.RequestLog()[n:] {
		if strings.HasPrefix(r, prefix) {
			out = append(out, r)
		}
	}
	return out
}

func TestNullSavedEntriesDoNotForceFullPasses(t *testing.T) {
	e := newEnv(t)
	ids := e.fake.AddSynthTracks(120)
	for i, id := range ids {
		e.fake.SavedTracks = append(e.fake.SavedTracks, fakespotify.Saved{ID: id, AddedAt: savedAt(i + 2)})
	}
	// A saved entry whose track Spotify returns as null, at the top.
	e.fake.SavedTracks = append([]fakespotify.Saved{{ID: "0000000000000000000000", AddedAt: savedAt(1)}}, e.fake.SavedTracks...)
	e.run(t, "library")
	got := e.requestsSince(0, "GET /v1/me/tracks")
	want := []string{"offset=0", "offset=50", "offset=100"}
	if len(got) != 3 {
		t.Fatalf("requests = %v", got)
	}
	for i, w := range want {
		if !strings.Contains(got[i], w) {
			t.Fatalf("page %d = %s, want %s", i, got[i], w)
		}
	}
	for range 2 {
		before := len(e.fake.RequestLog())
		res := e.run(t, "library")
		if n := len(e.requestsSince(before, "GET /v1/me/tracks")); n != 1 {
			t.Fatalf("unchanged run read %d pages: %v", n, res[0].Counts)
		}
	}
	if n := len(e.savedSet(t)); n != 120 {
		t.Fatalf("saved = %d", n)
	}
}

func TestFullPageOfNullEntriesKeepsTheRest(t *testing.T) {
	e := newEnv(t)
	ids := e.fake.AddSynthTracks(60)
	for i := range 50 {
		e.fake.SavedTracks = append(e.fake.SavedTracks, fakespotify.Saved{ID: fmt.Sprintf("gone%018d", i), AddedAt: savedAt(i + 1)})
	}
	for i, id := range ids {
		e.fake.SavedTracks = append(e.fake.SavedTracks, fakespotify.Saved{ID: id, AddedAt: savedAt(i + 100)})
	}
	e.run(t, "library")
	if n := len(e.savedSet(t)); n != 60 {
		t.Fatalf("saved = %d, want 60", n)
	}
}

func TestUnsaveDuringFullPassDoesNotDropOtherTracks(t *testing.T) {
	e := newEnv(t)
	ids := e.fake.AddSynthTracks(120)
	for i, id := range ids {
		e.fake.SavedTracks = append(e.fake.SavedTracks, fakespotify.Saved{ID: id, AddedAt: savedAt(i + 1)})
	}
	e.run(t, "library")
	// During a --full run, after the first page is served, the user unsaves
	// an item from that page: every later item shifts up by one.
	fired := false
	e.fake.Lock()
	e.fake.OnRequest = func(method, path string) {
		if path == "/v1/me/tracks" && !fired && len(e.fake.Requests) > 0 && strings.Contains(e.fake.Requests[len(e.fake.Requests)-1], "offset=50") {
			fired = true
			e.fake.SavedTracks = append(e.fake.SavedTracks[:10:10], e.fake.SavedTracks[11:]...)
		}
	}
	e.fake.Unlock()
	e.s.Full = true
	before := len(e.fake.RequestLog())
	e.run(t, "library")
	e.s.Full = false
	if !fired {
		t.Fatal("hook never fired")
	}
	if n := len(e.requestsSince(before, "GET /v1/me/tracks")); n != 6 {
		t.Fatalf("pages = %d; want an inconsistent pass and a retry (3+3)", n)
	}
	want := map[string]bool{}
	e.fake.Lock()
	for _, sv := range e.fake.SavedTracks {
		want[sv.ID] = true
	}
	e.fake.Unlock()
	got := e.savedSet(t)
	if len(got) != len(want) {
		t.Fatalf("saved = %d, want %d", len(got), len(want))
	}
	for id := range want {
		if !got[id] {
			t.Fatalf("still-saved track %s was deleted", id)
		}
	}
}

func TestFullRewritesKnownRows(t *testing.T) {
	e := newEnv(t)
	e.fake.SavedTracks = []fakespotify.Saved{{ID: fakespotify.TrackKerala, AddedAt: savedAt(1)}}
	e.run(t, "library")
	e.fake.Lock()
	e.fake.Tracks[fakespotify.TrackKerala] = []byte(strings.Replace(string(e.fake.Tracks[fakespotify.TrackKerala]), `"name": "Kerala"`, `"name": "Kerala (Remastered)"`, 1))
	e.fake.Unlock()
	e.run(t, "library")
	if n := e.count(t, `SELECT count(*) FROM tracks WHERE name = 'Kerala (Remastered)'`); n != 0 {
		t.Fatal("incremental run should not rewrite known rows")
	}
	e.s.Full = true
	e.run(t, "library")
	if n := e.count(t, `SELECT count(*) FROM tracks WHERE name = 'Kerala (Remastered)'`); n != 1 {
		t.Fatal("--full did not refresh the track")
	}
}

func TestPlaylistEditedDuringFetchIsStoredUnderTheRightSnapshot(t *testing.T) {
	e := newEnv(t)
	e.fake.Playlists = playlistsFixture()
	fired := false
	e.fake.OnRequest = func(method, path string) {
		if path == "/v1/playlists/6aWdjOr3Bf3yLeNhHnXmV1/items" && !fired {
			fired = true
			p := e.fake.Playlist("6aWdjOr3Bf3yLeNhHnXmV1")
			p.Items = p.Items[:1]
			p.Snapshot = "snapEdited"
		}
	}
	e.run(t, "playlists")
	if !fired {
		t.Fatal("hook never fired")
	}
	if n := e.count(t, `SELECT count(*) FROM playlists WHERE snapshot_id = 'snapA'`); n != 0 {
		t.Fatal("edited content stored under the stale snapshot")
	}
	if n := e.count(t, `SELECT count(*) FROM playlist_current WHERE snapshot_id = 'snapEdited'`); n != 1 {
		t.Fatalf("current items = %d", n)
	}
}

func TestUnreadablePlaylistIsSkipped(t *testing.T) {
	e := newEnv(t)
	e.fake.Playlists = append(playlistsFixture()[:1], &fakespotify.Playlist{ID: "2bOther0000000000000000", Name: "Other", OwnerID: fakespotify.MeID, Snapshot: "o1",
		Items: []fakespotify.Item{{URI: spotify.TrackURI(fakespotify.TrackComing)}}})
	e.fake.Queue("GET", "/v1/playlists/6aWdjOr3Bf3yLeNhHnXmV1/items", fakespotify.Response{Status: 404, Body: string(fakespotify.Fixture("error_404.json"))})
	res := e.run(t, "playlists")
	if c := res[0].Counts; c["playlist_errors"] != 1 || c["playlists_updated"] != 1 || len(res[0].Warnings) != 1 {
		t.Fatalf("result = %+v", res[0])
	}
	if n := e.count(t, `SELECT count(*) FROM playlist_current WHERE playlist_id = '2bOther0000000000000000'`); n != 1 {
		t.Fatal("later playlist not synced")
	}
	// Next run retries the one that failed.
	res = e.run(t, "playlists")
	if c := res[0].Counts; c["playlist_errors"] != 0 || c["playlists_updated"] != 1 {
		t.Fatalf("retry counts = %v", c)
	}
}

func TestFailingArtistLookupGoesToTheBack(t *testing.T) {
	e := newEnv(t)
	e.fake.SavedTracks = []fakespotify.Saved{
		{ID: fakespotify.TrackKerala, AddedAt: savedAt(1)},
		{ID: fakespotify.TrackComing, AddedAt: savedAt(2)},
	}
	e.fake.Queue("GET", "/v1/artists/"+fakespotify.ArtistBonobo, fakespotify.Response{Status: 400, Body: `{"error":{"status":400,"message":"invalid id"}}`})
	res := e.run(t, "library")
	if c := res[0].Counts; c["artist_lookups"] != 2 || c["artists_pending"] != 1 || len(res[0].Warnings) != 1 {
		t.Fatalf("result = %+v", res[0])
	}
	res = e.run(t, "library")
	if c := res[0].Counts; c["artist_lookups"] != 0 || c["artists_pending"] != 1 {
		t.Fatalf("failed lookup retried too soon: %v", c)
	}
	if _, err := e.db.Exec(`UPDATE artists SET lookup_failed_at = '2000-01-01T00:00:00Z' WHERE lookup_failed_at IS NOT NULL`); err != nil {
		t.Fatal(err)
	}
	res = e.run(t, "library")
	if c := res[0].Counts; c["artist_lookups"] != 1 || c["artists_pending"] != 0 {
		t.Fatalf("retry counts = %v", c)
	}
}

func TestServerErrorSkipsOneArtist(t *testing.T) {
	e := newEnv(t)
	e.fake.SavedTracks = []fakespotify.Saved{
		{ID: fakespotify.TrackKerala, AddedAt: savedAt(1)},
		{ID: fakespotify.TrackComing, AddedAt: savedAt(2)},
	}
	for range 10 {
		e.fake.Queue("GET", "/v1/artists/"+fakespotify.ArtistBonobo, fakespotify.Response{Status: 500, Body: `{"error":{"status":500,"message":"Server error"}}`})
	}
	res, err := e.s.Run(context.Background(), []string{"library"})
	if err != nil || res[0].Error != "" || len(res[0].Warnings) != 1 || res[0].Counts["artist_lookups"] != 2 {
		t.Fatalf("err=%v result=%+v", err, res[0])
	}
}

func TestPlaylistServerErrorIsSkipped(t *testing.T) {
	e := newEnv(t)
	e.fake.Playlists = playlistsFixture()
	for range 10 {
		e.fake.Queue("GET", "/v1/playlists/6aWdjOr3Bf3yLeNhHnXmV1/items", fakespotify.Response{Status: 502, Body: `{"error":{"status":502,"message":"Bad gateway"}}`})
	}
	res := e.run(t, "playlists")
	if res[0].Counts["playlist_errors"] != 1 {
		t.Fatalf("result = %+v", res[0])
	}
}

func TestPermanentTotalMismatchStillAppliesRemovals(t *testing.T) {
	e := newEnv(t)
	ids := e.fake.AddSynthTracks(120)
	for i, id := range ids {
		e.fake.SavedTracks = append(e.fake.SavedTracks, fakespotify.Saved{ID: id, AddedAt: savedAt(i + 1)})
	}
	// Spotify lists one entry twice: total says 121, only 120 distinct.
	e.fake.SavedTracks = append(e.fake.SavedTracks, e.fake.SavedTracks[5])
	res := e.run(t, "library")
	if n := len(e.savedSet(t)); n != 120 || len(res[0].Warnings) != 1 {
		t.Fatalf("saved = %d, result = %+v", n, res[0])
	}
	before := len(e.fake.RequestLog())
	e.run(t, "library")
	if n := len(e.requestsSince(before, "GET /v1/me/tracks")); n != 1 {
		t.Fatalf("unchanged run read %d pages", n)
	}
	e.fake.Lock()
	e.fake.SavedTracks = append(e.fake.SavedTracks[:20:20], e.fake.SavedTracks[21:]...)
	e.fake.Unlock()
	before = len(e.fake.RequestLog())
	res = e.run(t, "library")
	if n := len(e.savedSet(t)); n != 119 || res[0].Counts["tracks_removed"] != 1 {
		t.Fatalf("after unsave: saved = %d, result = %+v", n, res[0])
	}
	// One incremental page plus one full pass, not two.
	if n := len(e.requestsSince(before, "GET /v1/me/tracks")); n != 4 {
		t.Fatalf("pages = %d", n)
	}
}

func TestSuccessfulRunClearsRateLimit(t *testing.T) {
	e := newEnv(t)
	e.fake.Queue("GET", "/v1/me/tracks", fakespotify.Response{Status: 429, Body: string(fakespotify.Fixture("error_429_quota.json"))})
	e.s.Run(context.Background(), []string{"library"})
	if _, ok := backedOff(t, e.db, spotify.BucketLibrary); !ok {
		t.Fatal("rate limit not recorded")
	}
	// Later runs skip the library until then; a forced one that gets
	// answers clears it.
	if res, _ := e.s.Run(context.Background(), []string{"library"}); res[0].Skipped == "" {
		t.Fatalf("backed-off step ran: %+v", res[0])
	}
	e.s.Force = true
	e.run(t, "library")
	if _, ok := backedOff(t, e.db, spotify.BucketLibrary); ok {
		t.Fatal("rate limit not cleared after a successful run")
	}
}

func TestEmptyGenresStopLookupsUnlessForced(t *testing.T) {
	e := newEnv(t)
	ids := e.fake.AddSynthTracks(30)
	for i, id := range ids {
		e.fake.Followed = append(e.fake.Followed, fakespotify.SynthArtistID(id))
		_ = i
	}
	e.fake.SavedTracks = []fakespotify.Saved{{ID: fakespotify.TrackKerala, AddedAt: savedAt(1)}}
	e.fake.ArtistGenresEmpty = true
	e.s.ForceArtistLookups = false
	res := e.run(t, "library")
	if c := res[0].Counts; c["artist_lookups"] != 0 || c["artist_lookups_skipped"] != 1 || c["artists_pending"] != 1 {
		t.Fatalf("counts = %v", c)
	}
	e.s.ForceArtistLookups = true
	res = e.run(t, "library")
	if c := res[0].Counts; c["artist_lookups"] != 1 {
		t.Fatalf("forced counts = %v", c)
	}
}

func TestRateLimitIsRemembered(t *testing.T) {
	e := newEnv(t)
	e.fake.Queue("GET", "/v1/me/tracks", fakespotify.Response{Status: 429, Body: string(fakespotify.Fixture("error_429_quota.json"))})
	if _, err := e.s.Run(context.Background(), []string{"library"}); err == nil {
		t.Fatal("expected error")
	}
	b, ok := backedOff(t, e.db, spotify.BucketLibrary)
	if !ok || b.Bucket != spotify.BucketLibrary || b.Until.Before(time.Now().Add(50*time.Minute)) || !strings.Contains(b.Reason, "quota") {
		t.Fatalf("backoff = %+v, %v", b, ok)
	}
	if _, ok := backedOff(t, e.db, spotify.BucketPlays); ok {
		t.Fatal("a library quota error blocks plays")
	}
}

func TestPlaysAccumulateAndFlagGaps(t *testing.T) {
	e := newEnv(t)
	base := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	e.fake.Plays = []fakespotify.Play{
		{TrackID: fakespotify.TrackMaria, PlayedAt: base, ContextURI: "spotify:album:x"},
		{TrackID: fakespotify.TrackKerala, PlayedAt: base.Add(time.Minute)},
	}
	res := e.run(t, "plays")
	if c := res[0].Counts; c["plays_added"] != 2 || c["plays"] != 2 {
		t.Fatalf("counts = %v", c)
	}
	res = e.run(t, "plays")
	if c := res[0].Counts; c["plays_added"] != 0 || c["plays"] != 2 {
		t.Fatalf("rerun counts = %v", c)
	}
	if n := e.count(t, `SELECT count(*) FROM plays WHERE context_uri = 'spotify:album:x' AND played_at = '2026-11-30T12:00:00.000Z'`); n != 1 {
		t.Fatal("play not stored in normalized form")
	}
	// More than 50 new plays: Spotify only returns the latest 50.
	ids := e.fake.AddSynthTracks(60)
	for i, id := range ids {
		e.fake.Plays = append(e.fake.Plays, fakespotify.Play{TrackID: id, PlayedAt: base.Add(time.Hour + time.Duration(i)*time.Minute)})
	}
	res = e.run(t, "plays")
	if c := res[0].Counts; c["plays_added"] != 50 || c["plays_maybe_missed"] != 1 || len(res[0].Warnings) != 1 {
		t.Fatalf("gap counts = %+v", res[0])
	}
	if c := res[0].Counts; c["artist_lookups"] == 0 {
		t.Fatal("new artists from plays were not looked up")
	}
}

func TestTopCapturesOnlyChanges(t *testing.T) {
	e := newEnv(t)
	e.fake.Top["artists/short_term"] = []string{fakespotify.ArtistBonobo, fakespotify.ArtistKhruangbin}
	e.fake.Top["tracks/short_term"] = []string{fakespotify.TrackKerala}
	e.fake.Top["artists/long_term"] = []string{fakespotify.ArtistKhruangbin}
	res := e.run(t, "top")
	// Three rankings plus the three empty ones.
	if c := res[0].Counts; c["top_captures"] != 6 {
		t.Fatalf("counts = %v", c)
	}
	before := len(e.fake.RequestLog())
	res = e.run(t, "top")
	if res[0].Counts["top_skipped"] != 1 || len(e.fake.RequestLog()) != before {
		t.Fatalf("second run within 20h called Spotify: %v", res[0].Counts)
	}
	e.s.Full = true
	res = e.run(t, "top")
	if c := res[0].Counts; c["top_captures"] != 0 {
		t.Fatalf("unchanged ranking stored again: %v", c)
	}
	e.fake.Top["artists/short_term"] = []string{fakespotify.ArtistKhruangbin, fakespotify.ArtistBonobo}
	res = e.run(t, "top")
	if c := res[0].Counts; c["top_captures"] != 1 {
		t.Fatalf("changed ranking not stored: %v", c)
	}
	if n := e.count(t, `SELECT count(*) FROM top_current WHERE kind = 'artist' AND range = 'short_term' AND rank = 1 AND item_id = '`+fakespotify.ArtistKhruangbin+`'`); n != 1 {
		t.Fatal("top_current does not show the latest capture")
	}
	if n := e.count(t, `SELECT count(DISTINCT captured_at) FROM top_items WHERE kind = 'artist' AND range = 'short_term'`); n != 2 {
		t.Fatalf("captures kept = %d", n)
	}
}

func TestStatusReadsStepResults(t *testing.T) {
	e := newEnv(t)
	e.fake.SavedTracks = []fakespotify.Saved{{ID: fakespotify.TrackKerala, AddedAt: savedAt(1)}}
	e.run(t, "library")
	e.fake.Queue("GET", "/v1/me/player/recently-played", fakespotify.Response{Status: 429, Body: string(fakespotify.Fixture("error_429.json")), Header: map[string]string{"Retry-After": "600"}})
	e.s.Run(context.Background(), []string{"plays"})
	st, err := syncer.ReadStatus(context.Background(), e.db)
	if err != nil {
		t.Fatal(err)
	}
	if st.Steps[1].LastRun == nil || st.Steps[1].OKAt == "" || st.Steps[1].LastRun.Counts["tracks"] != 1 {
		t.Fatalf("library status = %+v", st.Steps[1])
	}
	if st.Steps[0].LastRun == nil || st.Steps[0].LastRun.Error == "" || st.Steps[0].OKAt != "" {
		t.Fatalf("plays status = %+v", st.Steps[0])
	}
	if st.Steps[3].LastRun != nil || st.RateLimitedUntil == "" || st.User != "" {
		t.Fatalf("status = %+v", st)
	}
}

func TestPlayGapHeuristic(t *testing.T) {
	e := newEnv(t)
	ids := e.fake.AddSynthTracks(200)
	base := time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)
	next := 0
	play := func(n int) {
		for range n {
			e.fake.Plays = append(e.fake.Plays, fakespotify.Play{TrackID: ids[next], PlayedAt: base.Add(time.Duration(next) * time.Minute)})
			next++
		}
	}
	check := func(name string, wantAdded int, wantGap bool) {
		t.Helper()
		res := e.run(t, "plays")
		c := res[0].Counts
		if c["plays_added"] != wantAdded || (c["plays_maybe_missed"] == 1) != wantGap || (len(res[0].Warnings) == 1) != wantGap {
			t.Fatalf("%s: %+v", name, res[0])
		}
	}
	play(10)
	check("first sync", 10, false)
	play(20)
	check("a page of fewer than 50", 20, false)
	play(30)
	check("a full page reaching back to stored plays", 30, false)
	gaps, err := store.PlayGaps(context.Background(), e.db)
	if err != nil || len(gaps) != 0 {
		t.Fatalf("gaps = %v, %v", gaps, err)
	}
	play(51)
	check("51 new", 50, true)
	gaps, _ = store.PlayGaps(context.Background(), e.db)
	if len(gaps) != 1 || gaps[0].After != "2026-11-30T00:59:00.000Z" || gaps[0].Before != "2026-11-30T01:01:00.000Z" {
		t.Fatalf("recorded gap = %+v", gaps)
	}
}

func (e *env) withLastfm(t *testing.T) *fakelastfm.Server {
	t.Helper()
	lfm := fakelastfm.New()
	t.Cleanup(lfm.Close)
	lfm.Seed()
	c := lastfm.New(lfm.APIKey)
	c.BaseURL, c.MinInterval = lfm.BaseURL(), 0
	c.Sleep = func(context.Context, time.Duration) error { return nil }
	e.s.LastFM, e.s.TagLookups = c, syncer.DefaultTagLookups
	return lfm
}

func TestTagsStep(t *testing.T) {
	e := newEnv(t)
	res := e.run(t, "tags")
	if c := res[0].Counts; c["tags_skipped"] != 1 || len(res[0].Warnings) != 0 {
		t.Fatalf("without Last.fm = %+v", res[0])
	}
	for i, id := range []string{fakespotify.TrackMaria, fakespotify.TrackKerala, fakespotify.TrackComing, fakespotify.TrackPromises} {
		e.fake.SavedTracks = append(e.fake.SavedTracks, fakespotify.Saved{ID: id, AddedAt: savedAt(i + 1)})
	}
	e.run(t, "library")
	lfm := e.withLastfm(t)
	artists := e.count(t, `SELECT count(DISTINCT name_key) FROM artists`)

	e.s.TagLookups = 2
	res = e.run(t, "tags")
	if c := res[0].Counts; c["lastfm_requests"] != 2 || c["artist_tags_fetched"]+c["tags_not_found"] != 2 || c["artists_untagged"] != artists-2 {
		t.Fatalf("budgeted = %+v", res[0])
	}
	e.s.TagLookups = syncer.DefaultTagLookups
	res = e.run(t, "tags")
	c := res[0].Counts
	if c["artists_untagged"] != 0 || c["tracks_untagged"] != 0 || c["tags_not_found"] == 0 || c["track_tags_fetched"] == 0 {
		t.Fatalf("full = %+v", res[0])
	}
	if n := e.count(t, `SELECT count(*) FROM lastfm_fetches WHERE status = 'not_found'`); n != c["tags_not_found"] {
		t.Fatalf("not_found lookups recorded = %d, want %d", n, c["tags_not_found"])
	}
	if n := e.count(t, `SELECT count(*) FROM artist_tags WHERE artist_key = 'khruangbin' AND tag = 'seen live'`); n != 0 {
		t.Fatal("personal tags stored")
	}
	before := len(lfm.RequestLog())
	if res = e.run(t, "tags"); res[0].Counts["lastfm_requests"] != 0 || len(lfm.RequestLog()) != before {
		t.Fatalf("fresh lookups repeated: %+v", res[0])
	}
	e.db.Exec(`UPDATE lastfm_fetches SET fetched_at = '2020-01-01T00:00:00Z' WHERE key = 'bonobo'`)
	if res = e.run(t, "tags"); res[0].Counts["artist_tags_fetched"] != 1 {
		t.Fatalf("stale lookup not refreshed: %+v", res[0])
	}

	e.db.Exec(`DELETE FROM lastfm_fetches`)
	lfm.Lock()
	lfm.FailNext = []int{10}
	lfm.Unlock()
	results, err := e.s.Run(context.Background(), []string{"tags"})
	if !errors.Is(err, lastfm.ErrBadKey) || results[0].Counts["lastfm_requests"] != 1 {
		t.Fatalf("bad key = %v %+v", err, results)
	}
	lfm.Lock()
	lfm.FailNext = []int{29, 29, 29, 29, 29}
	lfm.Unlock()
	if _, err = e.s.Run(context.Background(), []string{"tags"}); err == nil {
		t.Fatal("Last.fm rate limit not reported")
	}
	if _, ok := backedOff(t, e.db); ok {
		t.Fatal("a Last.fm rate limit set the Spotify back-off")
	}
	lfm.Lock()
	lfm.FailNext = []int{8, 8, 8, 8, 8}
	lfm.Unlock()
	res = e.run(t, "tags")
	if res[0].Counts["tag_errors"] != 1 || res[0].Counts["artists_untagged"] != 1 || len(res[0].Warnings) != 1 ||
		!strings.HasSuffix(res[0].Warnings[0], `"Bonobo": Last.fm error 8`) {
		t.Fatalf("temporary error on one lookup = %+v", res[0])
	}
}

func TestTagsStepStopsOnOutageAndSkipsBadTargets(t *testing.T) {
	e := newEnv(t)
	e.fake.SavedTracks = append(e.fake.SavedTracks, fakespotify.Saved{ID: fakespotify.TrackMaria, AddedAt: savedAt(1)},
		fakespotify.Saved{ID: fakespotify.TrackKerala, AddedAt: savedAt(2)})
	e.run(t, "library")
	lfm := e.withLastfm(t)

	// Two lookups in a row failing on Last.fm's side end the step.
	lfm.Lock()
	for range 10 {
		lfm.FailNext = append(lfm.FailNext, 16)
	}
	lfm.Unlock()
	res, err := e.s.Run(context.Background(), []string{"tags"})
	if err == nil || !strings.Contains(err.Error(), "Last.fm unavailable") {
		t.Fatalf("outage: %v", err)
	}
	if n := len(lfm.RequestLog()); n != 10 {
		t.Fatalf("requests during outage = %d, want 10 (two lookups' retries)", n)
	}
	if res[0].Counts["tag_errors"] != 2 {
		t.Fatalf("counts = %+v", res[0].Counts)
	}

	// A response of the wrong shape is skipped, not fatal, so it cannot
	// block the queue.
	lfm.Lock()
	lfm.FailNext = nil
	lfm.RawNext = []string{`{"toptags":{"tag":{"name":7}}}`}
	lfm.Unlock()
	res = e.run(t, "tags")
	if c := res[0].Counts; c["tag_errors"] != 1 || c["artist_tags_fetched"] == 0 {
		t.Fatalf("after bad response = %+v %v", c, res[0].Warnings)
	}

	// A proxy answering HTML to everything stops the step after three.
	if _, err := e.s.DB.Exec(`UPDATE lastfm_fetches SET fetched_at = '2000-01-01T00:00:00Z'`); err != nil {
		t.Fatal(err)
	}
	lfm.Lock()
	lfm.RawNext = []string{"<html>", "<html>", "<html>", "<html>"}
	lfm.Unlock()
	if _, err := e.s.Run(context.Background(), []string{"tags"}); err == nil || !strings.Contains(err.Error(), "3 lookups failed in a row") {
		t.Fatalf("bad responses: %v", err)
	}
}

// Without Explicit or Full, library and playlists run at most every 12
// hours; plays run every time.
func TestStepsRunWhenDue(t *testing.T) {
	e := newEnv(t)
	e.run(t, "plays", "library", "playlists")
	e.s.Explicit = false
	before := len(e.fake.RequestLog())
	res := e.run(t, "plays", "library", "playlists")
	if res[0].Skipped != "" || !strings.Contains(res[1].Skipped, "runs every 12h0m0s") || !strings.Contains(res[2].Skipped, "--only playlists") {
		t.Fatalf("results = %+v", res)
	}
	if got := e.fake.RequestLog()[before:]; len(got) != 1 || !strings.Contains(got[0], "recently-played") {
		t.Fatalf("requests = %v", got)
	}
	// Due again once 12 hours have passed since the last success.
	old := time.Now().Add(-syncer.PlaylistsEvery - time.Minute).UTC().Format(time.RFC3339)
	if _, err := e.db.ExecContext(context.Background(), `UPDATE sync_state SET value = ? WHERE key = 'step.playlists.ok_at'`, old); err != nil {
		t.Fatal(err)
	}
	if res := e.run(t, "library", "playlists"); res[0].Skipped == "" || res[1].Skipped != "" {
		t.Fatalf("after 12h = %+v", res)
	}
}
