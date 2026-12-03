package cli

import (
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/michaelyang12/spindle/internal/contract"
	"github.com/michaelyang12/spindle/internal/fakespotify"
	"github.com/michaelyang12/spindle/internal/store"
)

// gapCodes lists a profile's gap codes in order.
func gapCodes(p store.Profile) []string {
	var out []string
	for _, g := range p.Gaps.Items {
		out = append(out, g.Code)
	}
	return out
}

func TestProfileDocument(t *testing.T) {
	e := syncedCLI(t)
	e.ok("note", "artist:Khruangbin", "evening listening")
	e.stdin = `{"subject": "track:` + fakespotify.TrackKerala + `", "add": ["warm", "dinner"], "reason": "test"}`
	e.ok("tag", "apply")
	e.stdin = ""

	var p store.Profile
	e.docOK("profile", &p, "profile", "--limit", "1")
	if p.Library != (store.LibraryCounts{SavedTrackCount: 4, SavedAlbumCount: 1, FollowedArtistCount: 1, PlaylistCount: 1}) {
		t.Errorf("library = %+v", p.Library)
	}
	if p.Plays.PlayCount != 3 || p.Plays.RecentPlayCount != 3 || p.Plays.RecentWindowDays != 7 || p.Plays.FirstPlayedAt == nil {
		t.Errorf("plays = %+v", p.Plays)
	}
	med := p.TopArtists["medium_term"]
	if med.Total != 2 || len(med.Items) != 1 || med.Items[0].Rank != 1 || med.Items[0].Artist.ID != fakespotify.ArtistKhruangbin ||
		med.NextOffset == nil || *med.NextOffset != 1 || len(p.TopArtists) != 3 || len(p.TopTracks) != 3 {
		t.Errorf("top artists = %+v", p.TopArtists)
	}
	if g := med.Items[0].ArtistGenres; len(g.Genres) == 0 || g.GenreSource == nil || *g.GenreSource != store.GenreSourceSpotify {
		t.Errorf("top artist genres = %+v", g)
	}
	if r := p.RecentSaves; r.Total != 4 || r.Items[0].Track.ID != fakespotify.TrackKerala || r.Items[0].SavedAt != "2026-11-20T10:00:00.000Z" {
		t.Errorf("recent saves = %+v", r)
	}
	if n := p.Notes; n.Total != 1 || n.Items[0].Text != "evening listening" || subjectID(n.Items[0].Subject) != fakespotify.ArtistKhruangbin {
		t.Errorf("notes = %+v", n)
	}
	if tg := p.Tags; tg.Total != 2 || tg.Items[0].SubjectCount != 1 || tg.Items[0].SubjectCountByType.Track != 1 {
		t.Errorf("tags = %+v", tg)
	}
	if c := p.TagCoverage; c.TaggedLikedSongCount != 1 || c.TaggedLikedSongCountByKind.Mood != 1 || c.TaggedSubjectCountByType.Track != 1 {
		t.Errorf("tag coverage = %+v", c)
	}
	if d := p.Decades; d.Limit == nil || *d.Limit != 0 || d.Total != len(d.Items) || d.Items[0].Decade != 2010 {
		t.Errorf("decades = %+v", d)
	}
	if a := p.TopAffinity; a.Total == 0 || a.Items[0].Affinity.Max != 24 || a.Items[0].Affinity.Score <= 0 {
		t.Errorf("top affinity = %+v", a)
	}
	if o := p.OnRepeat; o.Total != 2 || o.Items[0].Track.ID != fakespotify.TrackMaria || o.Items[0].PlayCount != 2 {
		t.Errorf("on repeat = %+v", o)
	}
	i := slices.IndexFunc(p.Gaps.Items, func(g store.Gap) bool {
		return g.Code == store.GapTopRangeEmpty && g.Details["kind"] == "track" && g.Details["range"] == "long_term"
	})
	if i < 0 || slices.Contains(gapCodes(p), store.GapGenresUnavailable) || slices.Contains(gapCodes(p), store.GapNothingTagged) {
		t.Errorf("gaps = %v", p.Gaps.Items)
	}

	e.docOK("profile", &p, "profile", "--limit", "1", "--offset", "1")
	if med := p.TopArtists["medium_term"]; len(med.Items) != 1 || med.Items[0].Rank != 2 || med.NextOffset != nil || med.Offset != 1 {
		t.Errorf("second page = %+v", med)
	}
	if r := e.fail("profile", "--limit", "-1"); r.code != exitUsage {
		t.Errorf("negative limit: %d %s", r.code, r.stderr)
	}

	out := e.ok("profile", "--limit", "1")
	for _, want := range []string{"# Taste profile", "4 liked songs", "3 plays recorded", "## Top artists, last ~6 months (1 of 2)",
		"1. Khruangbin", "## Top tracks, last ~6 months", "## On repeat", "## Highest affinity tracks", "## Decades",
		"## Your notes (newest first)\n\n- artist Khruangbin: evening listening (", "## Missing data", "Spotify has no top tracks for long_term yet"} {
		if !strings.Contains(out, want) {
			t.Errorf("profile missing %q:\n%s", want, out)
		}
	}
	if !regexp.MustCompile(`## Recently liked \(1 of 4\)\n\n- Bonobo - Kerala \(\d{4}-\d{2}-\d{2}\)`).MatchString(out) {
		t.Errorf("recently liked line:\n%s", out)
	}
}

func TestProfileGapsOnEmptyLibrary(t *testing.T) {
	e := newCLI(t)
	e.login()
	e.ok("sync")
	var p store.Profile
	e.docOK("profile", &p, "profile")
	codes := gapCodes(p)
	for _, want := range []string{store.GapLibraryEmpty, store.GapNoPlays, store.GapTopRangeEmpty} {
		if !slices.Contains(codes, want) {
			t.Errorf("gaps %v lack %s", codes, want)
		}
	}
	if !slices.IsSorted(codes) || slices.Contains(codes, store.GapNoTopData) {
		t.Errorf("gaps = %v", codes)
	}
	i := slices.IndexFunc(p.Gaps.Items, func(g store.Gap) bool { return g.Code == store.GapNoPlays })
	acts := p.Gaps.Items[i].Actions
	if len(acts) != 2 || strings.Join(acts[0].Argv, " ") != "spindle sync --only plays --json" || !acts[1].RequiresConfirmation {
		t.Errorf("no_plays actions = %+v", acts)
	}
	if p.Plays.FirstPlayedAt != nil || p.RecentSaves.Total != 0 || p.Decades.Total != 0 {
		t.Errorf("empty profile = %+v", p)
	}
	e.exec(`DELETE FROM top_items`)
	e.exec(`DELETE FROM top_captures`)
	e.docOK("profile", &p, "profile")
	if codes := gapCodes(p); !slices.Contains(codes, store.GapNoTopData) || slices.Contains(codes, store.GapTopRangeEmpty) {
		t.Errorf("no top data: %v", codes)
	}
	if out := e.ok("profile"); !strings.Contains(out, "no top artists or tracks captured: spindle sync --only top --full") {
		t.Errorf("missing data text:\n%s", out)
	}
}

func TestProfileEdgeData(t *testing.T) {
	e := syncedCLI(t)
	e.exec(`UPDATE saved_tracks SET added_at = '' WHERE track_id = ?`, fakespotify.TrackKerala)
	e.exec(`INSERT INTO playlists (id, name, owner_id, snapshot_id, public, collaborative, managed)
		SELECT 'empty00000000000000000', 'Empty', owner_id, 's', 0, 0, 0 FROM playlists LIMIT 1`)
	now := time.Now().UTC()
	e.exec(`INSERT OR REPLACE INTO sync_state (key, value, updated_at) VALUES ('plays.gaps', ?, 'x')`,
		`[{"after":"2026-01-01T00:00:00.000Z","before":"2026-01-02T00:00:00.000Z","detected_at":"2026-01-02T01:00:00Z"},`+
			`{"after":"`+now.Add(-3*time.Hour).Format(store.MilliTime)+`","before":"`+now.Add(-time.Hour).Format(store.MilliTime)+
			`","detected_at":"`+now.Format(time.RFC3339)+`"}]`)
	var p store.Profile
	e.docOK("profile", &p, "profile")
	// A liked song without a saved time has no place in newest-first order.
	if p.RecentSaves.Total != 3 || p.Library.SavedTrackCount != 4 {
		t.Errorf("recent saves = %+v", p.RecentSaves)
	}
	i := slices.IndexFunc(p.PlaylistsBySize.Items, func(r contract.PlaylistRef) bool { return r.Name == "Empty" })
	if i != 1 || p.PlaylistsBySize.Items[i].TrackCount != 0 {
		t.Errorf("playlists by size = %+v", p.PlaylistsBySize)
	}
	// Only the gap detected in the last 30 days counts.
	if p.PlayGaps.Total != 1 || !strings.HasSuffix(p.PlayGaps.Items[0].DetectedAt, ".000Z") {
		t.Errorf("play gaps = %+v", p.PlayGaps)
	}
	j := slices.IndexFunc(p.Gaps.Items, func(g store.Gap) bool { return g.Code == store.GapPlaysMaybeMissed })
	if j < 0 || p.Gaps.Items[j].Details["gap_count"] != float64(1) || len(p.Gaps.Items[j].Actions) != 1 {
		t.Errorf("gaps = %+v", p.Gaps.Items)
	}
	if out := e.ok("profile"); !strings.Contains(out, "## Plays maybe missed (last 30 days)") || !strings.Contains(out, "- Empty (0 items)") {
		t.Errorf("profile:\n%s", out)
	}
}

func TestTopArtistsAndTracks(t *testing.T) {
	e := syncedCLI(t)
	var tracks store.TopTracks
	e.docOK("top.tracks", &tracks, "top", "tracks", "--range", "medium", "--limit", "1")
	l := tracks.Tracks
	if tracks.Range != "medium_term" || tracks.State != store.TopStateOK || tracks.PreviousCapturedAt != nil || l.Total != 2 ||
		len(l.Items) != 1 || l.Items[0].Track.Name != "Maria También" || l.Items[0].Movement != store.MoveUnknown ||
		l.NextOffset == nil || *l.NextOffset != 1 {
		t.Fatalf("top tracks = %+v", tracks)
	}
	e.docOK("top.tracks", &tracks, "top", "tracks", "--offset", "1")
	if l := tracks.Tracks; len(l.Items) != 1 || l.Items[0].Rank != 2 || l.Items[0].Track.ID != fakespotify.TrackKerala {
		t.Fatalf("second page = %+v", l)
	}

	// A newer capture: Kerala up, Maria down, Friday Morning new.
	const at = "2099-01-01T00:00:00.000Z"
	e.exec(`INSERT INTO top_captures (kind, range, captured_at, size) VALUES ('track', 'medium_term', ?, 3)`, at)
	e.exec(`INSERT INTO top_items (kind, range, rank, item_id, captured_at) VALUES
		('track', 'medium_term', 1, ?1, ?4), ('track', 'medium_term', 2, ?2, ?4), ('track', 'medium_term', 3, ?3, ?4)`,
		fakespotify.TrackKerala, fakespotify.TrackMaria, fakespotify.TrackFriday, at)
	e.docOK("top.tracks", &tracks, "top", "tracks")
	var moves []string
	for _, it := range tracks.Tracks.Items {
		moves = append(moves, it.Movement)
	}
	if tracks.CapturedAt != at || tracks.PreviousCapturedAt == nil || !slices.Equal(moves, []string{"up", "down", "new"}) ||
		*tracks.Tracks.Items[0].PreviousRank != 2 || tracks.Tracks.Items[2].PreviousRank != nil {
		t.Fatalf("moves = %v, %+v", moves, tracks)
	}
	if out := e.ok("top", "tracks"); !strings.Contains(out, "+1") || !strings.Contains(out, "new") || !strings.Contains(out, "MOVE vs") {
		t.Fatalf("top tracks table:\n%s", out)
	}

	var artists store.TopArtists
	e.docOK("top.artists", &artists, "top", "artists")
	if a := artists.Artists; a.Total != 2 || a.Items[0].Artist.Name != "Khruangbin" || len(a.Items[0].Genres) == 0 || a.Items[0].PreviousRank != nil {
		t.Fatalf("top artists = %+v", artists)
	}
	out := e.ok("top", "artists")
	if !strings.Contains(out, "Top artists, last ~6 months") || !strings.Contains(out, "Khruangbin") || !strings.Contains(out, fakespotify.ArtistKhruangbin) {
		t.Fatalf("top artists:\n%s", out)
	}

	e.docOK("top.tracks", &tracks, "top", "tracks", "--range", "long")
	if tracks.State != store.TopStateEmptyCapture || tracks.Tracks.Total != 0 || tracks.CapturedAt == "" {
		t.Fatalf("empty range = %+v", tracks)
	}
	if out := e.ok("top", "tracks", "--range", "long"); !strings.Contains(out, "Spotify returned no top tracks for the last ~year") {
		t.Fatalf("empty range table:\n%s", out)
	}
	e.exec(`DELETE FROM top_captures WHERE kind = 'track' AND range = 'long_term'`)
	r, ej := e.failJSON("top", "tracks", "--range", "long")
	if r.code != exitNotFound || ej.Code != "no_data_yet" || fixArgv(ej) != "spindle sync --only top --full" {
		t.Fatalf("top never captured: %s", r.stderr)
	}
	if r := e.fail("top", "artists", "--range", "decade"); r.code != exitUsage {
		t.Fatalf("bad range: %d %s", r.code, r.stderr)
	}
	if r := e.fail("top", "artists", "--offset", "-1"); r.code != exitUsage {
		t.Fatalf("negative offset: %d %s", r.code, r.stderr)
	}
}

func TestTopTags(t *testing.T) {
	e := newCLI(t)
	e.login()
	e.seedLibrary()
	e.ok("sync", "--only", "library")
	r, ej := e.failJSON("top", "tags")
	if r.code != exitNotFound || r.stdout != "" || ej.Code != "no_data_yet" || fixArgv(ej) != "spindle sync --only top --full" {
		t.Fatalf("never captured: %d %q %s", r.code, r.stdout, r.stderr)
	}
	e.ok("sync", "--only", "top")
	var tags store.TopTags
	e.docOK("top.tags", &tags, "top", "tags")
	if tags.Range != "medium_term" || tags.CapturedAt == "" || tags.State != store.TopStateOK || tags.TopArtistCount != 2 || len(tags.Tags.Items) == 0 {
		t.Fatalf("top tags = %+v", tags)
	}
	if top := tags.Tags.Items[0]; top.Weight <= 0 || top.ArtistCount == 0 || len(top.ExampleArtists) == 0 || !slices.Equal(top.Sources, []string{"spotify"}) {
		t.Fatalf("top tag = %+v", top)
	}
	e.docOK("top.tags", &tags, "top", "tags", "--limit", "1", "--offset", "1")
	if len(tags.Tags.Items) != 1 || tags.Tags.Offset != 1 {
		t.Fatalf("paged tags = %+v", tags.Tags)
	}
	e.exec(`UPDATE artists SET genres = '[]'`)
	e.docOK("top.tags", &tags, "top", "tags")
	if tags.State != store.TopStateNoGenres || tags.Tags.Total != 0 {
		t.Fatalf("no genres = %+v", tags)
	}
	if out := e.ok("top", "tags"); !strings.Contains(out, "Your top artists have no genre tags or Spotify genres") {
		t.Fatalf("no genres table:\n%s", out)
	}
	e.exec(`INSERT INTO top_captures (kind, range, captured_at, size) VALUES ('artist', 'medium_term', '2099-01-01T00:00:00.000Z', 0)`)
	e.docOK("top.tags", &tags, "top", "tags")
	if tags.TopArtistCount != 0 || tags.State != store.TopStateEmptyCapture {
		t.Fatalf("empty capture = %+v", tags)
	}
	var artists store.TopArtists
	e.docOK("top.artists", &artists, "top", "artists")
	if artists.State != store.TopStateEmptyCapture || artists.Artists.Total != 0 || artists.PreviousCapturedAt == nil {
		t.Fatalf("empty artists capture = %+v", artists)
	}
}

func TestGenreTagViews(t *testing.T) {
	e := newCLI(t)
	e.login()
	e.seedLibrary()
	var res struct {
		Steps []struct {
			Step string `json:"step"`
		} `json:"steps"`
	}
	e.docOK("sync", &res, "sync")
	if len(res.Steps) != 4 || res.Steps[3].Step != "top" {
		t.Fatalf("steps = %+v", res.Steps)
	}
	if r := e.fail("sync", "--only", "tags"); r.code != exitUsage {
		t.Fatalf("--only tags: %d %s", r.code, r.stderr)
	}
	e.exec(`UPDATE artists SET genres = '[]'`)
	e.stdin = `{"subject": "artist:` + fakespotify.ArtistKhruangbin + `", "add": ["funk", "soul"], "reason": "test"}`
	e.ok("tag", "apply")
	e.stdin = ""

	out := e.ok("show", "artist", "khruangbin")
	if !strings.Contains(out, "funk") || strings.Contains(out, "lastfm") {
		t.Fatalf("show artist:\n%s", out)
	}
	var tags store.TopTags
	e.docOK("top.tags", &tags, "top", "tags")
	if len(tags.Tags.Items) != 2 || !slices.Equal(tags.Tags.Items[0].Sources, []string{"tag"}) {
		t.Fatalf("top tags = %+v", tags)
	}
	if out = e.ok("top", "tags"); !strings.Contains(out, "funk") || !strings.Contains(out, "tag") {
		t.Fatalf("top tags:\n%s", out)
	}
	var artists store.TopArtists
	e.docOK("top.artists", &artists, "top", "artists")
	if g := artists.Artists.Items[0].ArtistGenres; !slices.Equal(g.Genres, []string{"funk", "soul"}) || *g.GenreSource != store.GenreSourceTag {
		t.Fatalf("top artist genres = %+v", g)
	}
	var p store.Profile
	e.docOK("profile", &p, "profile")
	if len(p.Genres.Items) != 2 || p.Genres.Items[0].Genre != "funk" {
		t.Fatalf("profile genres = %+v", p.Genres)
	}
	out = e.ok("profile")
	if !strings.Contains(out, "## Genres") || !strings.Contains(out, "funk") || strings.Contains(out, "Last.fm") {
		t.Fatalf("profile genres:\n%s", out)
	}
	for _, gone := range []string{"similar", "discover"} {
		if r := e.fail(gone, "x"); r.code != exitUsage {
			t.Errorf("%s still runs: %d %s", gone, r.code, r.stderr)
		}
	}
}
