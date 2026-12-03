package store_test

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"os"
	"path/filepath"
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

func TestFindReturnsCreditsAndAlbum(t *testing.T) {
	ctx := context.Background()
	db := openTemp(t)
	seed(t, db)
	// A comma in a name must survive: it is what detail could not show.
	exec(t, db, `UPDATE artists SET name = 'Sanders, Pharoah' WHERE id = ?`, fakespotify.ArtistPharoah)

	res, err := store.Find(ctx, db, []string{"promises"}, []string{"track", "album"}, 20, "")
	if err != nil {
		t.Fatal(err)
	}
	if res.Total != 2 {
		t.Fatalf("promises = %+v", res.Items)
	}
	want := []store.Ref{{ID: fakespotify.ArtistFloating, Name: "Floating Points"}, {ID: fakespotify.ArtistPharoah, Name: "Sanders, Pharoah"}}
	tr, al := res.Items[0], res.Items[1]
	if tr.Type != "track" || fmt.Sprint(tr.Artists) != fmt.Sprint(want) {
		t.Fatalf("track artists = %+v", tr.Artists)
	}
	if tr.Album == nil || *tr.Album != (store.Ref{ID: fakespotify.AlbumPromises, Name: "Promises"}) {
		t.Fatalf("track album = %+v", tr.Album)
	}
	if tr.Detail != "Floating Points, Sanders, Pharoah / Promises" || tr.Extra != "" {
		t.Fatalf("track detail = %q, extra = %q", tr.Detail, tr.Extra)
	}
	if al.Type != "album" || fmt.Sprint(al.Artists) != fmt.Sprint(want) || al.Album != nil {
		t.Fatalf("album row = %+v", al)
	}
	if !strings.HasPrefix(al.Detail, "Floating Points, Sanders, Pharoah") || strings.Contains(al.Extra, "Floating") {
		t.Fatalf("album detail = %q, extra = %q", al.Detail, al.Extra)
	}

	res, _ = store.Find(ctx, db, []string{"bonobo"}, []string{"artist"}, 20, "")
	if res.Total != 1 || res.Items[0].Artists != nil || res.Items[0].Album != nil || res.Items[0].Extra != res.Items[0].Detail {
		t.Fatalf("artist row = %+v", res.Items)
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
	exec(t, db, `INSERT INTO plays (played_at, track_id) VALUES (?, ?)`, time.Now().UTC().Format(store.MilliTime), fakespotify.TrackMaria)
	p, err = store.BuildProfile(ctx, db, 5)
	if err != nil {
		t.Fatal(err)
	}
	if p.SavedTracks != 1 || p.Plays != 1 || p.Plays7d != 1 || len(p.OnRepeat.Items) != 1 || *p.OnRepeat.Items[0].Count != 1 || len(p.Affinity.Items) == 0 || p.Affinity.Items[0].Score <= 0 || len(p.Decades.Items) == 0 {
		t.Fatalf("profile = %+v", p)
	}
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
	for _, kind := range []string{"artist", "track"} {
		top, err := store.TopItems(ctx, db, kind, "short_term", 0, "narrow it")
		if err != nil {
			t.Fatal(err)
		}
		if top.Total != 1 || top.Shown != 1 || top.Hint != "" {
			t.Errorf("%s: total %d, shown %d, hint %q; want 1, 1 and no hint", kind, top.Total, top.Shown, top.Hint)
		}
	}
	p, err := store.BuildProfile(ctx, db, 10)
	if err != nil {
		t.Fatal(err)
	}
	for label, sec := range map[string]store.Section{"top_artists": p.TopArtists["short_term"], "top_tracks": p.TopTracks["short_term"]} {
		if sec.Total != 1 || len(sec.Items) != 1 {
			t.Errorf("profile %s: total %d, items %d; want 1 and 1", label, sec.Total, len(sec.Items))
		}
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
	p, err := store.BuildProfile(ctx, db, 5)
	if err != nil {
		t.Fatal(err)
	}
	gaps := strings.Join(p.Gaps, "\n")
	if !strings.Contains(gaps, "artists not looked up yet") || strings.Contains(gaps, "no genres") {
		t.Fatalf("before lookups: %v", p.Gaps)
	}
	exec(t, db, `UPDATE artists SET fetched_at = '2026-11-01T00:00:00Z'`)
	if p, _ = store.BuildProfile(ctx, db, 5); strings.Contains(strings.Join(p.Gaps, "\n"), "not looked up") {
		t.Fatalf("artists marked missing still pending: %v", p.Gaps)
	}
	for i := range 25 {
		exec(t, db, `INSERT INTO artists (id, name, genres, raw, fetched_at) VALUES (?, ?, '[]', '{}', '2026-11-01T00:00:00Z')`,
			fmt.Sprintf("art%019d", i), fmt.Sprintf("Artist %d", i))
	}
	exec(t, db, `UPDATE artists SET genres = '[]'`)
	exec(t, db, `INSERT INTO artists (id, name) VALUES ('pending0000000000000000', 'Pending')`)
	p, _ = store.BuildProfile(ctx, db, 5)
	gaps = strings.Join(p.Gaps, "\n")
	if !strings.Contains(gaps, "Spotify returns no genres") || strings.Contains(gaps, "--artist-lookups") || strings.Contains(gaps, "not looked up") {
		t.Fatalf("genres empty: %v", p.Gaps)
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

	top, err := store.TopTags(ctx, db, "medium_term", 0, "")
	if err != nil || len(top.Items) != 2 {
		t.Fatalf("top tags = %+v, %v", top, err)
	}
	for _, tg := range top.Items {
		want := map[string]string{"funk": "yours,spotify", "soul": "yours"}[tg.Tag]
		if tg.Score != 1 || strings.Join(tg.Sources, ",") != want {
			t.Errorf("%s = %+v, want score 1 from %s (counted once)", tg.Tag, tg, want)
		}
	}

	// Texas Sun is the liked song; its artists are Khruangbin and Leon Bridges.
	p, err := store.BuildProfile(ctx, db, 10)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]int{}
	for _, it := range p.Genres.Items {
		got[it.Name] = *it.Count
	}
	if p.Genres.Total != 2 || got["funk"] != 1 || got["soul"] != 1 {
		t.Fatalf("profile genres = %+v", p.Genres)
	}
	items, err := store.TopItems(ctx, db, "artist", "medium_term", 0, "")
	if err != nil || len(items.Items) != 1 || items.Items[0].Detail != "funk, soul" {
		t.Fatalf("top artist detail = %+v, %v", items, err)
	}
}

func TestFindMarksExactMatches(t *testing.T) {
	ctx := context.Background()
	db := openTemp(t)
	seed(t, db)
	exec(t, db, `UPDATE tracks SET name = 'Kerala (Live)' WHERE id = ?`, fakespotify.TrackBreak)
	exec(t, db, `UPDATE tracks SET name = 'Texas Sun - Remastered 2020' WHERE id = ?`, fakespotify.TrackTexasSun)
	exec(t, db, `UPDATE artists SET name = 'Tyler, The Creator' WHERE id = ?`, fakespotify.ArtistPharoah)
	// The live version outranks the studio one by affinity.
	exec(t, db, `INSERT INTO saved_tracks (track_id, added_at) VALUES (?, '2026-11-02T00:00:00Z')`, fakespotify.TrackBreak)

	exact := func(words ...string) map[string]bool {
		t.Helper()
		res, err := store.Find(ctx, db, words, store.FindTypes, 0, "")
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]bool{}
		for _, r := range res.Items {
			if r.Exact {
				out[r.ID] = true
			}
		}
		return out
	}
	for _, tc := range []struct {
		words []string
		want  []string
	}{
		{[]string{"Bonobo", "-", "Kerala"}, []string{fakespotify.TrackKerala}},
		{[]string{"kerala", "BONOBO"}, []string{fakespotify.TrackKerala}},
		{[]string{"kerala"}, []string{fakespotify.TrackKerala}},
		{[]string{"Kerala", "(Live)"}, []string{fakespotify.TrackBreak}},
		{[]string{"bonobo"}, []string{fakespotify.ArtistBonobo}},
		// The album Texas Sun by Khruangbin is exact too.
		{[]string{"khruangbin", "texas", "sun"}, []string{fakespotify.TrackTexasSun, "4PWBTB6NYSKQwfo79I3prg"}},
		{[]string{"Tyler,", "The", "Creator", "-", "Promises", "-", "Movement", "1"}, []string{fakespotify.TrackPromises}},
		{[]string{"Promises"}, []string{fakespotify.AlbumPromises}},
		{[]string{"maria"}, nil},
	} {
		got := exact(tc.words...)
		if len(got) != len(tc.want) {
			t.Errorf("%q: exact = %v, want %v", tc.words, got, tc.want)
			continue
		}
		for _, id := range tc.want {
			if !got[id] {
				t.Errorf("%q: exact = %v, want %v", tc.words, got, tc.want)
			}
		}
	}

	res, err := store.Find(ctx, db, []string{"bonobo", "kerala"}, []string{"track"}, 1, "")
	if err != nil || res.Total != 2 || len(res.Items) != 1 || res.Items[0].ID != fakespotify.TrackKerala || !res.Items[0].Exact {
		t.Fatalf("exact match not first under a limit = %+v, %v", res, err)
	}
}
