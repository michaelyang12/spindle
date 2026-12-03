package cli

import (
	"slices"
	"strings"
	"testing"

	"github.com/michaelyang12/spindle/internal/contract"
	"github.com/michaelyang12/spindle/internal/fakespotify"
	"github.com/michaelyang12/spindle/internal/spotify"
)

const (
	mixID          = "AnotherMixPlaylist0001"
	missingTrackID = "0000000000000000000000"
)

// showCLI is a synced library with a second playlist, "Another Mix", that
// holds Maria twice, C-Side (not liked), a local file with no added date
// and a track Spotify no longer returns.
func showCLI(t *testing.T) *cliEnv {
	e := newCLI(t)
	e.login()
	e.seedLibrary()
	e.fake.Lock()
	e.fake.Playlists = append(e.fake.Playlists, &fakespotify.Playlist{
		ID: mixID, Name: "Another Mix", Description: "late nights", OwnerID: fakespotify.MeID, Snapshot: "snapB",
		Items: []fakespotify.Item{
			{URI: spotify.TrackURI(fakespotify.TrackMaria), AddedAt: "2026-09-01T00:00:00Z", AddedBy: fakespotify.MeID},
			{URI: spotify.TrackURI(fakespotify.TrackCSide), AddedAt: "2026-09-02T00:00:00Z", AddedBy: fakespotify.MeID},
			{URI: spotify.TrackURI(fakespotify.TrackMaria), AddedAt: "2026-09-03T00:00:00Z", AddedBy: fakespotify.MeID},
			{URI: fakespotify.LocalURI},
			{URI: spotify.TrackURI(missingTrackID), AddedAt: "2026-09-04T00:00:00Z", AddedBy: fakespotify.MeID},
		},
	})
	e.fake.Unlock()
	e.ok("sync")
	return e
}

func wantOrder(t *testing.T, label string, got, want []string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s order = %v, want %v", label, got, want)
	}
}

// wantPage checks a List's paging fields.
func wantPage[T any](t *testing.T, label string, l contract.List[T], items, total, limit, offset int, next *int) {
	t.Helper()
	if len(l.Items) != items || l.Total != total || l.Limit == nil || *l.Limit != limit || l.Offset != offset ||
		(next == nil) != (l.NextOffset == nil) || (next != nil && *next != *l.NextOffset) {
		t.Errorf("%s page = items %d total %d limit %v offset %d next %v; want %d %d %d %d %v",
			label, len(l.Items), l.Total, l.Limit, l.Offset, l.NextOffset, items, total, limit, offset, next)
	}
}

func intp(n int) *int { return &n }

func TestShowTrack(t *testing.T) {
	e := showCLI(t)
	e.ok("tag", "add", maria, "warm", "--reason", "unhurried groove")
	e.ok("note", maria, "first note")
	e.ok("note", maria, "second note")

	var d contract.TrackDetail
	e.docOK("show.track", &d, "show", "track", maria)
	if d.ID != fakespotify.TrackMaria || d.Name != "Maria También" || d.Artists[0].ID != fakespotify.ArtistKhruangbin ||
		d.Album == nil || d.Album.ID != fakespotify.AlbumConTodo || d.Release == nil || *d.Release != (contract.Release{Date: "2018-01-26", Precision: "day"}) ||
		d.SavedAt == nil || *d.SavedAt != "2026-11-18T10:00:00.000Z" || d.PlayCount != 2 || d.LastPlayedAt == nil ||
		d.Affinity.Max != contract.AffinityMax || d.Affinity.Score <= 0 || d.Affinity.Components.Saved <= 0 {
		t.Fatalf("track = %+v", d)
	}
	if len(d.Tags) != 1 || d.Tags[0].Tag != "warm" || d.Tags[0].Reason != "unhurried groove" || !strings.HasSuffix(d.Tags[0].TaggedAt, "Z") {
		t.Fatalf("tags = %+v", d.Tags)
	}
	wantPage(t, "notes", d.Notes, 2, 2, 0, 0, nil)
	wantOrder(t, "notes", d.Notes.Order, []string{"-judgment_id"})
	if d.Notes.Items[0].Text != "second note" || d.Notes.Items[1].Text != "first note" {
		t.Fatalf("notes not newest first: %+v", d.Notes.Items)
	}

	// Maria sits twice in Another Mix and once in Sunday Slow.
	wantPage(t, "playlists", d.Playlists, 3, 3, 20, 0, nil)
	wantOrder(t, "playlists", d.Playlists.Order, []string{"playlist.name_key", "playlist.id", "position"})
	var got []string
	for _, p := range d.Playlists.Items {
		got = append(got, p.Playlist.Name+"#"+string(rune('0'+p.Position)))
	}
	wantOrder(t, "playlist entries", got, []string{"Another Mix#0", "Another Mix#2", "Sunday Slow#0"})

	e.docOK("show.track", &d, "show", "track", maria, "--limit", "2")
	wantPage(t, "playlists --limit 2", d.Playlists, 2, 3, 2, 0, intp(2))
	e.docOK("show.track", &d, "show", "track", maria, "--limit", "2", "--offset", "2")
	wantPage(t, "playlists --offset 2", d.Playlists, 1, 3, 2, 2, nil)
	if d.Playlists.Items[0].Playlist.ID != sundayID || d.Notes.Total != 2 || len(d.Tags) != 1 {
		t.Fatalf("second page = %+v", d)
	}
	if out := e.ok("show", "track", maria, "--limit", "1"); !strings.Contains(out, "Another Mix (#1); 2 more (--offset 1)") {
		t.Fatalf("show track text paging:\n%s", out)
	}

	// Kerala: liked, never played, in one playlist.
	e.docOK("show.track", &d, "show", "track", "Bonobo - Kerala")
	if d.PlayCount != 0 || d.LastPlayedAt != nil || d.ISRC == nil || d.Playlists.Total != 1 || d.Playlists.Items[0].Position != 1 {
		t.Fatalf("kerala = %+v", d)
	}
	out := e.ok("show", "track", "Bonobo - Kerala")
	for _, want := range []string{"Kerala", fakespotify.TrackKerala, "Bonobo", "Migration", "4:10", "2026-11-20T10:00:00.000Z", "Sunday Slow (#2)"} {
		if !strings.Contains(out, want) {
			t.Errorf("show track missing %q:\n%s", want, out)
		}
	}

	// A track with no stored album, ISRC or duration.
	e.exec(`UPDATE tracks SET album_id = NULL, isrc = NULL, duration_ms = NULL WHERE id = ?`, fakespotify.TrackKerala)
	e.docOK("show.track", &d, "show", "track", fakespotify.TrackKerala)
	if d.Album != nil || d.Release != nil || d.ISRC != nil || d.DurationMS != nil {
		t.Fatalf("nulls = %+v", d)
	}
}

func TestShowArtist(t *testing.T) {
	e := showCLI(t)
	e.ok("note", "artist:"+fakespotify.ArtistKhruangbin, "trio from Houston")

	var d contract.ArtistDetail
	e.docOK("show.artist", &d, "show", "artist", "khruangbin")
	if d.Name != "Khruangbin" || !d.Followed || len(d.Genres) == 0 || d.SavedTrackCount != 3 || d.SavedAlbumCount != 0 ||
		d.Notes.Total != 1 || d.Notes.Items[0].Text != "trio from Houston" {
		t.Fatalf("artist = %+v", d)
	}
	// Liked songs newest first, then tracks not liked.
	wantPage(t, "tracks", d.Tracks, 4, 4, 20, 0, nil)
	wantOrder(t, "tracks", d.Tracks.Order, []string{"-saved_at", "name_key", "id"})
	var ids []string
	for _, it := range d.Tracks.Items {
		ids = append(ids, it.Track.ID)
	}
	wantOrder(t, "artist tracks", ids, []string{fakespotify.TrackTexasSun, fakespotify.TrackMaria, fakespotify.TrackFriday, fakespotify.TrackCSide})
	if s := d.Tracks.Items[0].SavedAt; s == nil || *s != "2026-11-19T10:00:00.000Z" || d.Tracks.Items[3].SavedAt != nil {
		t.Fatalf("saved_at = %+v", d.Tracks.Items)
	}

	e.docOK("show.artist", &d, "show", "artist", "khruangbin", "--limit", "3")
	wantPage(t, "tracks --limit 3", d.Tracks, 3, 4, 3, 0, intp(3))
	e.docOK("show.artist", &d, "show", "artist", "khruangbin", "--limit", "3", "--offset", "3")
	wantPage(t, "tracks --offset 3", d.Tracks, 1, 4, 3, 3, nil)
	if d.Tracks.Items[0].Track.ID != fakespotify.TrackCSide {
		t.Fatalf("second page = %+v", d.Tracks.Items)
	}
	out := e.ok("show", "artist", "khruangbin", "--limit", "3")
	if !strings.Contains(out, "3 of 4 shown. Pass --offset 3 for more") || !strings.Contains(out, "trio from Houston") {
		t.Fatalf("show artist text:\n%s", out)
	}

	// An artist with no genres from Spotify and nothing liked.
	e.docOK("show.artist", &d, "show", "artist", fakespotify.ArtistLeon)
	if d.Followed || d.SavedTrackCount != 1 || d.Notes.Total != 0 || d.Notes.Items == nil || d.Tags == nil {
		t.Fatalf("leon = %+v", d)
	}
}

func TestShowAlbum(t *testing.T) {
	e := showCLI(t)

	var d contract.AlbumDetail
	e.docOK("show.album", &d, "show", "album", fakespotify.AlbumMigration)
	if d.Name != "Migration" || len(d.Artists) != 1 || d.Artists[0].ID != fakespotify.ArtistBonobo || d.Year == nil || *d.Year != 2017 ||
		d.AlbumType == nil || *d.AlbumType != "album" || d.TotalTrackCount == nil || *d.TotalTrackCount != 12 ||
		d.SavedAt == nil || *d.SavedAt != "2026-10-01T00:00:00.000Z" {
		t.Fatalf("album = %+v", d)
	}
	wantPage(t, "tracks", d.Tracks, 2, 2, 20, 0, nil)
	wantOrder(t, "tracks", d.Tracks.Order, []string{"disc_number", "track_number", "name_key", "id"})
	if tr := d.Tracks.Items[0]; tr.Track.ID != fakespotify.TrackBreak || *tr.DiscNumber != 1 || *tr.TrackNumber != 3 ||
		d.Tracks.Items[1].Track.ID != fakespotify.TrackKerala {
		t.Fatalf("album tracks = %+v", d.Tracks.Items)
	}

	e.docOK("show.album", &d, "show", "album", fakespotify.AlbumMigration, "--limit", "1")
	wantPage(t, "tracks --limit 1", d.Tracks, 1, 2, 1, 0, intp(1))
	e.docOK("show.album", &d, "show", "album", fakespotify.AlbumMigration, "--limit", "1", "--offset", "5")
	wantPage(t, "tracks past the end", d.Tracks, 0, 2, 1, 5, nil)

	// Not saved, with no album type, release, total or track numbers.
	e.exec(`UPDATE albums SET album_type = NULL, release_date = NULL, total_tracks = NULL WHERE id = ?`, fakespotify.AlbumConTodo)
	e.exec(`UPDATE tracks SET disc_number = NULL, track_number = NULL WHERE album_id = ?`, fakespotify.AlbumConTodo)
	e.docOK("show.album", &d, "show", "album", fakespotify.AlbumConTodo)
	if d.SavedAt != nil || d.AlbumType != nil || d.Release != nil || d.TotalTrackCount != nil || d.Year != nil ||
		d.Tracks.Total != 2 || d.Tracks.Items[0].DiscNumber != nil || d.Tracks.Items[0].TrackNumber != nil {
		t.Fatalf("con todo = %+v", d)
	}
	// Equal (null) numbers fall back to the name: Friday Morning, then Maria.
	if d.Tracks.Items[0].Track.ID != fakespotify.TrackFriday {
		t.Fatalf("tie order = %+v", d.Tracks.Items)
	}
	if out := e.ok("show", "album", fakespotify.AlbumConTodo); !strings.Contains(out, "Con Todo El Mundo") || !strings.Contains(out, "Maria") {
		t.Fatalf("show album text:\n%s", out)
	}
}

func TestShowPlaylist(t *testing.T) {
	e := showCLI(t)

	var d contract.PlaylistDetail
	e.docOK("show.playlist", &d, "show", "playlist", "Another Mix", "--limit", "0")
	if d.ID != mixID || d.Description == nil || *d.Description != "late nights" || d.OwnerID != fakespotify.MeID ||
		d.SnapshotID == nil || *d.SnapshotID != "snapB" || d.FetchedAt == nil || d.RemovedAt != nil || d.TrackCount != 5 || d.Managed {
		t.Fatalf("playlist = %+v", d)
	}
	wantPage(t, "entries", d.Entries, 5, 5, 0, 0, nil)
	wantOrder(t, "entries", d.Entries.Order, []string{"position"})
	var kinds []string
	for _, en := range d.Entries.Items {
		kinds = append(kinds, en.Kind)
	}
	wantOrder(t, "entry kinds", kinds, []string{"track", "track", "track", "local", "unavailable"})
	if l := d.Entries.Items[3]; l.URI == nil || *l.URI != fakespotify.LocalURI || l.Track != nil || l.Name == nil || l.AddedAt != nil {
		t.Fatalf("local entry = %+v", l)
	}
	if u := d.Entries.Items[4]; u.URI != nil || u.Track != nil || u.Name != nil || u.AddedAt == nil {
		t.Fatalf("unavailable entry = %+v", u)
	}
	if tr := d.Entries.Items[1]; tr.Track == nil || tr.Track.ID != fakespotify.TrackCSide || *tr.AddedAt != "2026-09-02T00:00:00.000Z" {
		t.Fatalf("track entry = %+v", tr)
	}

	e.docOK("show.playlist", &d, "show", "playlist", "SUNDAY SLOW", "--limit", "2")
	wantPage(t, "sunday --limit 2", d.Entries, 2, 3, 2, 0, intp(2))
	if d.Entries.Items[0].Track.Artists[0].Name != "Khruangbin" || d.Entries.Items[1].Position != 1 {
		t.Fatalf("sunday entries = %+v", d.Entries.Items)
	}
	e.docOK("show.playlist", &d, "show", "playlist", "sunday slow", "--limit", "2", "--offset", "2")
	wantPage(t, "sunday --offset 2", d.Entries, 1, 3, 2, 2, nil)
	if ep := d.Entries.Items[0]; ep.Kind != "episode" || *ep.URI != fakespotify.EpisodeURI || *ep.Name != "Crate Digging, Episode 12" {
		t.Fatalf("episode entry = %+v", ep)
	}

	out := e.ok("show", "playlist", "Sunday Slow", "--limit", "2")
	if !strings.Contains(out, "Maria") || strings.Contains(out, "Crate") || !strings.Contains(out, "2 of 3 shown") {
		t.Fatalf("show playlist:\n%s", out)
	}
	out = e.ok("show", "playlist", "sunday slow", "--limit", "0")
	if !strings.Contains(out, "Crate Digging, Episode 12") || !strings.Contains(out, fakespotify.EpisodeURI) {
		t.Fatalf("episode name or URI missing:\n%s", out)
	}
	if out := e.ok("show", "playlist", mixID); !strings.Contains(out, "(unavailable)") || !strings.Contains(out, fakespotify.LocalURI) {
		t.Fatalf("show playlist kinds:\n%s", out)
	}
	r := e.fail("show", "playlist", "Today's Top Hits")
	if !strings.Contains(r.stderr, "no playlist") {
		t.Fatalf("followed playlist should not be stored: %s", r.stderr)
	}
	r = e.fail("show", "track", "Khruangbin - ")
	if !strings.Contains(r.stderr, fakespotify.TrackMaria) || !strings.Contains(r.stderr, "fix: spindle show track <one of the candidate URIs>") || r.code != exitNotFound {
		t.Fatalf("ambiguous: %s", r.stderr)
	}
}

func TestShowRefusesBadPages(t *testing.T) {
	e := showCLI(t)
	for _, args := range [][]string{
		{"show", "track", maria, "--limit", "-1"},
		{"show", "playlist", sundayID, "--offset", "-2"},
		{"show", "artist:" + fakespotify.ArtistBonobo, "--limit", "-1"},
	} {
		if r, ej := e.failJSON(args...); r.code != exitUsage || ej.Code != "usage" {
			t.Errorf("%v: %d %s", args, r.code, r.stderr)
		}
	}
}

func TestShowTakesASubject(t *testing.T) {
	e := newCLI(t)
	e.login()
	e.seedLibrary()
	e.ok("sync")
	for _, args := range [][]string{
		{"show", "track:" + fakespotify.TrackMaria},
		{"show", "--json", "spotify:track:" + fakespotify.TrackMaria},
		{"show", "https://open.spotify.com/track/" + fakespotify.TrackMaria, "--json"},
	} {
		if out := e.ok(args...); !strings.Contains(out, "Maria") {
			t.Fatalf("%v:\n%s", args, out)
		}
	}
	var d contract.TrackDetail
	e.docOK("show.track", &d, "show", "spotify:track:"+fakespotify.TrackMaria)
	if d.ID != fakespotify.TrackMaria {
		t.Fatalf("subject json = %+v", d)
	}
	if out := e.ok("show", "playlist:"+sundayID, "--limit", "1"); !strings.Contains(out, "Sunday Slow") {
		t.Fatalf("show playlist subject with flags:\n%s", out)
	}
	if r := e.fail("show", "Bonobo"); r.code != exitUsage || !strings.Contains(r.stderr, "give a type") {
		t.Fatalf("show without a type: %d %s", r.code, r.stderr)
	}
	if r := e.fail("show", "track:"+fakespotify.TrackMaria, "--limit", "x"); r.code != exitUsage || !strings.Contains(r.stderr, "fix: spindle show track --help") {
		t.Fatalf("bad flag through a subject: %d %s", r.code, r.stderr)
	}
	if r := e.fail("show", "track:Khruangbin"); r.code != exitNotFound || !strings.Contains(r.stderr, "fix: spindle show <one of the candidate URIs>") {
		t.Fatalf("ambiguous subject: %d %s", r.code, r.stderr)
	}
	if r := e.fail("show", "track:"); r.code != exitUsage || !strings.Contains(r.stderr, `"track:" names no track`) {
		t.Fatalf("empty subject: %d %s", r.code, r.stderr)
	}
	if r := e.fail("show", fakespotify.EpisodeURI); r.code != exitUsage || !strings.Contains(r.stderr, "cannot show an episode") {
		t.Fatalf("episode: %d %s", r.code, r.stderr)
	}
	if out := e.ok("show", "track:"+fakespotify.TrackMaria, "--help"); !strings.Contains(out, "spindle show track <ref>") {
		t.Fatalf("subject --help:\n%s", out)
	}
	if out := e.ok("show", "--json"); !strings.Contains(out, "Available Commands") {
		t.Fatalf("show --json alone:\n%s", out)
	}
	if out := e.ok("show", "--help"); !strings.Contains(out, "can stand") {
		t.Fatalf("show --help:\n%s", out)
	}
}
