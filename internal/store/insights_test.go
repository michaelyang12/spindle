package store_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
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
	exec(t, db, `INSERT INTO playlist_items (playlist_id, position, uri, track_id) VALUES
		('p1', 0, 'u', ?1), ('p1', 1, 'u', ?1), ('p2', 0, 'u', ?1)`, fakespotify.TrackMaria)
	if got := affinity(t, db, fakespotify.TrackMaria); got != 2 {
		t.Fatalf("two playlists (one twice) = %v, want 2", got)
	}
	exec(t, db, `INSERT INTO top_items (kind, range, rank, item_id, captured_at) VALUES ('track', 'short_term', 1, ?1, 'a'), ('track', 'long_term', 26, ?1, 'a')`, fakespotify.TrackMaria)
	recordCaptures(t, db)
	if got := affinity(t, db, fakespotify.TrackMaria); got != 2+2*1.0+4*0.5 {
		t.Fatalf("with top ranks = %v, want 6", got)
	}
	now := time.Now().UTC()
	exec(t, db, `INSERT INTO plays (played_at, track_id) VALUES (?, ?), (?, ?)`,
		now.Format(store.MilliTime), fakespotify.TrackKerala, now.Add(-30*24*time.Hour).Format(store.MilliTime), fakespotify.TrackKerala)
	want := 0.5 * (1 + math.Exp(-1))
	if got := affinity(t, db, fakespotify.TrackKerala); math.Abs(got-want) > 0.002 {
		t.Fatalf("plays = %v, want %v", got, want)
	}
	for i := range 40 {
		exec(t, db, `INSERT INTO plays (played_at, track_id) VALUES (?, ?)`, now.Add(-time.Duration(i+1)*time.Minute).Format(store.MilliTime), fakespotify.TrackBreak)
	}
	if got := affinity(t, db, fakespotify.TrackBreak); got != 5 {
		t.Fatalf("play cap = %v, want 0.5*10", got)
	}
	m, err := store.AffinityModel(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	if w := m.Weights; w.Saved != 3 || w.PlaylistCap != 5 || w.PerPlay != 0.5 || w.PlayCap != 10 || w.PlayDecayDays != 30 ||
		!strings.HasPrefix(m.Formula, "track_affinity.score = 3*saved + 1*min(playlists, 5)") {
		t.Fatalf("affinity model = %+v", m)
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
	recordCaptures(t, db)
	top, err := store.GetTopArtists(ctx, db, "medium_term", store.Paging{Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	items := top.Artists.Items
	if top.Artists.Total != 3 || items[0].Artist.ID != fakespotify.ArtistBonobo || *items[0].PreviousRank != 2 || items[0].Movement != store.MoveUp ||
		items[1].Movement != store.MoveDown || items[2].Movement != store.MoveNew || items[2].PreviousRank != nil {
		t.Fatalf("top = %+v", top)
	}
	if top.State != store.TopStateOK || top.PreviousCapturedAt == nil || *top.PreviousCapturedAt != "2026-11-01T00:00:00.000Z" {
		t.Fatalf("top capture = %+v", top.TopCapture)
	}
	if g := items[0].ArtistGenres; len(g.Genres) != 2 || g.Genres[0] != "downtempo" || *g.GenreSource != store.GenreSourceSpotify {
		t.Fatalf("spotify genres = %+v", g)
	}
	tags, err := store.GetTopTags(ctx, db, "medium_term", store.Paging{Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	if tags.Tags.Total != 3 || tags.Tags.Items[0].Tag != "funk" || tags.Tags.Items[0].Weight != 1.98 || tags.Tags.Items[0].ArtistCount != 2 ||
		tags.Tags.Items[0].ExampleArtists[0].ID != fakespotify.ArtistBonobo || tags.TopArtistCount != 3 {
		t.Fatalf("tags = %+v", tags)
	}
	if _, err := store.GetTopTracks(ctx, db, "short_term", store.Paging{Limit: 20}); !errors.Is(err, store.ErrNeverCaptured) {
		t.Fatalf("never captured: %v", err)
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
	now := time.Now()
	opts := store.ProfileOptions{Paging: store.Paging{Limit: 5}, AsOf: now}
	p, err := store.BuildProfile(ctx, db, opts)
	if err != nil {
		t.Fatal(err)
	}
	if codes := gapCodes(p); !slices.Contains(codes, store.GapLibraryEmpty) || !slices.Contains(codes, store.GapNoPlays) || p.Library.SavedTrackCount != 0 {
		t.Fatalf("empty profile = %+v", p)
	}
	seed(t, db)
	exec(t, db, `INSERT INTO plays (played_at, track_id) VALUES (?, ?)`, now.UTC().Format(store.MilliTime), fakespotify.TrackMaria)
	p, err = store.BuildProfile(ctx, db, opts)
	if err != nil {
		t.Fatal(err)
	}
	if p.Library.SavedTrackCount != 1 || p.Plays.PlayCount != 1 || p.Plays.RecentPlayCount != 1 || len(p.OnRepeat.Items) != 1 ||
		p.OnRepeat.Items[0].PlayCount != 1 || len(p.TopAffinity.Items) == 0 || p.TopAffinity.Items[0].Affinity.Score <= 0 || len(p.Decades.Items) == 0 {
		t.Fatalf("profile = %+v", p)
	}
	// The windows end at the evaluation time: a day earlier, the play is
	// in the future and does not count.
	p, err = store.BuildProfile(ctx, db, store.ProfileOptions{Paging: opts.Paging, AsOf: now.Add(-24 * time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if p.Plays.RecentPlayCount != 0 || p.OnRepeat.Total != 0 {
		t.Fatalf("as of yesterday = %+v %+v", p.Plays, p.OnRepeat)
	}
}

func gapCodes(p *store.Profile) []string {
	var codes []string
	for _, g := range p.Gaps.Items {
		codes = append(codes, g.Code)
	}
	return codes
}

// TestTopTotalCountsListedRows checks that a top item whose artist or track
// row is missing is left out of total as well as items, so total never
// promises rows that no limit can list.
func TestTopTotalCountsListedRows(t *testing.T) {
	ctx := context.Background()
	db := openTemp(t)
	seed(t, db)
	exec(t, db, `INSERT INTO top_items (kind, range, rank, item_id, captured_at) VALUES
		('artist', 'short_term', 1, ?1, '2026-11-02T00:00:00.000Z'), ('artist', 'short_term', 2, 'gone', '2026-11-02T00:00:00.000Z'),
		('track', 'short_term', 1, 'gone', '2026-11-02T00:00:00.000Z'), ('track', 'short_term', 2, ?2, '2026-11-02T00:00:00.000Z')`,
		fakespotify.ArtistBonobo, fakespotify.TrackKerala)
	recordCaptures(t, db)
	artists, err := store.GetTopArtists(ctx, db, "short_term", store.Paging{})
	if err != nil {
		t.Fatal(err)
	}
	tracks, err := store.GetTopTracks(ctx, db, "short_term", store.Paging{})
	if err != nil {
		t.Fatal(err)
	}
	if artists.Artists.Total != 1 || len(artists.Artists.Items) != 1 || tracks.Tracks.Total != 1 || len(tracks.Tracks.Items) != 1 ||
		artists.Artists.NextOffset != nil {
		t.Errorf("top: artists %+v, tracks %+v; want 1 each", artists.Artists, tracks.Tracks)
	}
	p, err := store.BuildProfile(ctx, db, store.ProfileOptions{Paging: store.Paging{Limit: 10}, AsOf: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if a, tr := p.TopArtists["short_term"], p.TopTracks["short_term"]; a.Total != 1 || len(a.Items) != 1 || tr.Total != 1 || len(tr.Items) != 1 {
		t.Errorf("profile top: artists %+v, tracks %+v; want 1 each", a, tr)
	}
}

// recordCaptures adds the top_captures rows for top_items inserted directly.
func recordCaptures(t *testing.T, db *store.DB) {
	t.Helper()
	exec(t, db, `INSERT OR IGNORE INTO top_captures (kind, range, captured_at, size)
		SELECT kind, range, captured_at, count(*) FROM top_items GROUP BY kind, range, captured_at`)
}

func TestProfileArtistLookupGaps(t *testing.T) {
	ctx := context.Background()
	db := openTemp(t)
	seed(t, db)
	exec(t, db, `UPDATE artists SET fetched_at = NULL, raw = NULL`)
	opts := store.ProfileOptions{Paging: store.Paging{Limit: 5}, AsOf: time.Now()}
	p, err := store.BuildProfile(ctx, db, opts)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(p.Gaps.Items, func(g store.Gap) bool { return g.Code == store.GapArtistLookupsPending })
	if i < 0 || slices.Contains(gapCodes(p), store.GapGenresUnavailable) || p.Gaps.Items[i].Details["per_run"] != store.DefaultArtistLookups {
		t.Fatalf("before lookups: %+v", p.Gaps)
	}
	exec(t, db, `UPDATE artists SET fetched_at = '2026-11-01T00:00:00Z'`)
	if p, _ = store.BuildProfile(ctx, db, opts); slices.Contains(gapCodes(p), store.GapArtistLookupsPending) {
		t.Fatalf("artists marked missing still pending: %+v", p.Gaps)
	}
	for i := range 25 {
		exec(t, db, `INSERT INTO artists (id, name, genres, raw, fetched_at) VALUES (?, ?, '[]', '{}', '2026-11-01T00:00:00Z')`,
			fmt.Sprintf("art%019d", i), fmt.Sprintf("Artist %d", i))
	}
	exec(t, db, `UPDATE artists SET genres = '[]'`)
	exec(t, db, `INSERT INTO artists (id, name) VALUES ('pending0000000000000000', 'Pending')`)
	p, _ = store.BuildProfile(ctx, db, opts)
	if codes := gapCodes(p); !slices.Contains(codes, store.GapGenresUnavailable) || slices.Contains(codes, store.GapArtistLookupsPending) {
		t.Fatalf("genres empty: %v", codes)
	}
	if !slices.IsSortedFunc(p.Gaps.Items, func(a, b store.Gap) int { return strings.Compare(a.Code, b.Code) }) {
		t.Fatalf("gaps out of order: %v", gapCodes(p))
	}
}

func TestGenresMergeYourTagsAndSpotify(t *testing.T) {
	ctx := context.Background()
	db := openTemp(t)
	seed(t, db)
	exec(t, db, `UPDATE artists SET genres = '["Funk"]' WHERE id = ?`, fakespotify.ArtistKhruangbin)
	exec(t, db, `INSERT INTO top_items (kind, range, rank, item_id, captured_at) VALUES ('artist', 'medium_term', 1, ?, 'a')`, fakespotify.ArtistKhruangbin)
	recordCaptures(t, db)
	tags, err := store.LookupTags(ctx, db, []string{"funk", "soul"})
	if err != nil {
		t.Fatal(err)
	}
	khruangbin := store.Subject{Type: "artist", ID: fakespotify.ArtistKhruangbin, Name: "Khruangbin"}
	if _, err := store.ApplyTags(ctx, db, []store.Subject{khruangbin}, tags, "add", "test"); err != nil {
		t.Fatal(err)
	}
	// A mood tag is not a genre.
	mood, err := store.LookupTags(ctx, db, []string{"warm"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.ApplyTags(ctx, db, []store.Subject{khruangbin}, mood, "add", "test"); err != nil {
		t.Fatal(err)
	}

	top, err := store.GetTopTags(ctx, db, "medium_term", store.Paging{})
	if err != nil || len(top.Tags.Items) != 2 {
		t.Fatalf("top tags = %+v, %v", top, err)
	}
	for _, tg := range top.Tags.Items {
		want := map[string]string{"funk": "tag,spotify", "soul": "tag"}[tg.Tag]
		if tg.Weight != 1 || strings.Join(tg.Sources, ",") != want {
			t.Errorf("%s = %+v, want weight 1 from %s (counted once)", tg.Tag, tg, want)
		}
	}

	// Texas Sun is the liked song; its artists are Khruangbin and Leon Bridges.
	p, err := store.BuildProfile(ctx, db, store.ProfileOptions{Paging: store.Paging{Limit: 10}, AsOf: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]int{}
	for _, it := range p.Genres.Items {
		got[it.Genre] = it.LikedSongCount
	}
	if p.Genres.Total != 2 || got["funk"] != 1 || got["soul"] != 1 {
		t.Fatalf("profile genres = %+v", p.Genres)
	}
	items, err := store.GetTopArtists(ctx, db, "medium_term", store.Paging{})
	if err != nil || len(items.Artists.Items) != 1 {
		t.Fatalf("top artists = %+v, %v", items, err)
	}
	if g := items.Artists.Items[0].ArtistGenres; strings.Join(g.Genres, ", ") != "funk, soul" || *g.GenreSource != store.GenreSourceTag {
		t.Fatalf("top artist genres = %+v", g)
	}
}
