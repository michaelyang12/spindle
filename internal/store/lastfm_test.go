package store_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/michaelyang12/spindle/internal/fakespotify"
	"github.com/michaelyang12/spindle/internal/store"
)

func TestCleanTags(t *testing.T) {
	in := []store.TagCount{
		{Name: "Psychedelic", Count: 100}, {Name: " psychedelic ", Count: 90}, {Name: "seen live", Count: 80},
		{Name: "Psychedelic  Rock", Count: 50}, {Name: "rare", Count: 4}, {Name: "", Count: 50},
	}
	for i := range 20 {
		in = append(in, store.TagCount{Name: fmt.Sprintf("tag %d", i), Count: 10})
	}
	got := store.CleanTags(in)
	if len(got) != store.MaxTagsKept || got[0] != (store.TagCount{Name: "psychedelic", Count: 100}) || got[1].Name != "psychedelic rock" || got[2].Name != "tag 0" {
		t.Fatalf("CleanTags = %+v", got)
	}
}

func TestNameKeysAndLocalLookups(t *testing.T) {
	ctx := context.Background()
	db := openTemp(t)
	seed(t, db)
	var key string
	if err := db.QueryRow(`SELECT name_key FROM tracks WHERE id = ?`, fakespotify.TrackMaria).Scan(&key); err != nil || key != "maria tambien" {
		t.Fatalf("track name_key = %q, %v", key, err)
	}
	local, err := store.LocalArtistsByKey(ctx, db, []string{"khruangbin", "khruangbin", "nobody"})
	if err != nil || len(local) != 1 || local["khruangbin"].ID != fakespotify.ArtistKhruangbin || local["khruangbin"].SavedTracks != 1 {
		t.Fatalf("local artists = %+v, %v", local, err)
	}
	id, ok, err := store.LocalTrackByName(ctx, db, "KHRUANGBIN", "maría también")
	if err != nil || !ok || id != fakespotify.TrackMaria {
		t.Fatalf("local track = %q %v %v", id, ok, err)
	}
	if _, ok, _ := store.LocalTrackByName(ctx, db, "Bonobo", "Maria También"); ok {
		t.Fatal("matched a title under the wrong artist")
	}
	artist, title, err := store.MainArtist(ctx, db, fakespotify.TrackMaria)
	if err != nil || artist != "Khruangbin" || title != "Maria También" {
		t.Fatalf("main artist = %q %q %v", artist, title, err)
	}

	// Spotify's suffixes do not hide a library track, but a version does.
	if _, err := db.Exec(`UPDATE tracks SET name = 'Texas Sun - Remastered 2020', name_key = 'texas sun - remastered 2020' WHERE id = ?`, fakespotify.TrackTexasSun); err != nil {
		t.Fatal(err)
	}
	if id, ok, err := store.LocalTrackByName(ctx, db, "Khruangbin", "Texas Sun"); err != nil || !ok || id != fakespotify.TrackTexasSun {
		t.Fatalf("suffixed title = %q %v %v", id, ok, err)
	}
	if _, ok, _ := store.LocalTrackByName(ctx, db, "Khruangbin", "Texas Sun (Live)"); ok {
		t.Fatal("a live version matched the studio track")
	}
	for _, other := range []string{"Texas Sun (Taylor's Version)", "Texas Sun - Part 2", "Texas Sun - Piano Version", "Texas Sun - Live at Knebworth"} {
		if _, ok, _ := store.LocalTrackByName(ctx, db, "Khruangbin", other); ok {
			t.Fatalf("%q matched the library's Texas Sun", other)
		}
	}
	if _, title, _ := store.MainArtist(ctx, db, fakespotify.TrackTexasSun); title != "Texas Sun" {
		t.Fatalf("title for Last.fm = %q", title)
	}
}

func TestLastfmRefs(t *testing.T) {
	ctx := context.Background()
	db := openTemp(t)
	seed(t, db)
	for ref, want := range map[string]string{
		"KHRUANGBIN": "Khruangbin",
		"spotify:artist:" + fakespotify.ArtistBonobo: "Bonobo",
		"Leon": "Leon",
		"Air":  "Air",
	} {
		if got, err := store.LastfmArtist(ctx, db, ref); err != nil || got != want {
			t.Errorf("LastfmArtist(%q) = %q, %v; want %q", ref, got, err, want)
		}
	}
	var nf *store.NotFoundError
	if _, err := store.LastfmArtist(ctx, db, "spotify:artist:0000000000000000000000"); !errors.As(err, &nf) || !nf.ByID {
		t.Fatalf("unknown artist URI: %v", err)
	}
	if a, tr, err := store.LastfmTrack(ctx, db, "maria tambien"); err != nil || a != "Khruangbin" || tr != "Maria También" {
		t.Fatalf("title only = %q %q %v", a, tr, err)
	}
	if a, tr, err := store.LastfmTrack(ctx, db, "Men I Trust - Show Me How"); err != nil || a != "Men I Trust" || tr != "Show Me How" {
		t.Fatalf("outside the library = %q %q %v", a, tr, err)
	}
	if _, _, err := store.LastfmTrack(ctx, db, "Some Unknown Title"); !errors.As(err, &nf) || nf.ByID {
		t.Fatalf("title only, unknown: %v", err)
	}
}

func TestCleanTitle(t *testing.T) {
	for in, want := range map[string]string{
		"Texas Sun - Remastered 2020":     "Texas Sun",
		"Get Lucky (feat. Pharrell)":      "Get Lucky",
		"Song - 2011 Remaster (Mono)":     "Song",
		"Kerala (Live)":                   "Kerala (Live)",
		"Alive - Live":                    "Alive - Live",
		"Mix Tape - Radio Edit":           "Mix Tape - Radio Edit",
		"Song - Live Version":             "Song - Live Version",
		"Song (Live with the LSO)":        "Song (Live with the LSO)",
		"Love Story (Taylor's Version)":   "Love Story (Taylor's Version)",
		"Echoes - Part 2":                 "Echoes - Part 2",
		"Song - Single Version":           "Song",
		"Song - 25th Anniversary Edition": "Song",
		"Song [2009 Digital Remaster]":    "Song",
		"Hey Jude - Remastered 2015":      "Hey Jude",
	} {
		if got := store.CleanTitle(in); got != want {
			t.Errorf("CleanTitle(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestTagBookkeeping(t *testing.T) {
	ctx := context.Background()
	db := openTemp(t)
	seed(t, db)
	artists, tracks, err := store.CountUntagged(ctx, db)
	if err != nil || artists == 0 || tracks == 0 {
		t.Fatalf("untagged = %d %d %v", artists, tracks, err)
	}
	now := time.Now()
	todo, err := store.ArtistsNeedingTags(ctx, db, now, 100)
	if err != nil || len(todo) != artists {
		t.Fatalf("artists needing tags = %+v, %v", todo, err)
	}
	if todo[0].Key != "khruangbin" {
		t.Fatalf("most credited artist not first: %+v", todo)
	}
	if err := store.RecordFetch(ctx, db, store.MethodArtistTags, "khruangbin", "ok", "Khruangbin"); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveArtistTags(ctx, db, "khruangbin", []store.TagCount{{Name: "Funk", Count: 100}, {Name: "seen live", Count: 90}}); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordFetch(ctx, db, store.MethodArtistTags, "bonobo", "not_found", ""); err != nil {
		t.Fatal(err)
	}
	if todo, _ = store.ArtistsNeedingTags(ctx, db, now.Add(-time.Hour), 100); len(todo) != artists-2 {
		t.Fatalf("fetched artists still listed: %+v", todo)
	}
	if todo, _ = store.ArtistsNeedingTags(ctx, db, now.Add(time.Hour), 100); len(todo) != artists {
		t.Fatalf("stale lookups not listed: %+v", todo)
	}
	if k := todo[len(todo)-2:]; !(k[0].Key == "bonobo" || k[0].Key == "khruangbin") {
		t.Fatalf("stale artists should come last: %+v", todo)
	}
	f, ok, err := store.GetFetch(ctx, db, store.MethodArtistTags, "bonobo")
	if err != nil || !ok || f.Status != "not_found" || time.Since(f.FetchedAt) > time.Minute {
		t.Fatalf("fetch = %+v %v %v", f, ok, err)
	}
	tags, err := store.ArtistTags(ctx, db, []string{"khruangbin", "bonobo"})
	if err != nil || len(tags["khruangbin"]) != 1 || tags["khruangbin"][0].Name != "funk" || len(tags["bonobo"]) != 0 {
		t.Fatalf("artist tags = %+v, %v", tags, err)
	}
	if a, _, _ := store.CountUntagged(ctx, db); a != artists-2 {
		t.Fatalf("untagged after two lookups = %d", a)
	}
	tt, err := store.TracksNeedingTags(ctx, db, now, 1)
	if err != nil || len(tt) != 1 || tt[0].Key != fakespotify.TrackTexasSun || tt[0].Artist == "" || tt[0].Track != "Texas Sun" {
		t.Fatalf("tracks needing tags = %+v, %v", tt, err)
	}
}

func TestSimilarCacheRoundTrip(t *testing.T) {
	ctx := context.Background()
	db := openTemp(t)
	key := store.SimilarKey("Khruangbin", "María También")
	if key != "khruangbin\tmaria tambien" {
		t.Fatalf("key = %q", key)
	}
	items := []store.SimilarItem{{Artist: "Men I Trust", Track: "Show Me How", Match: 1}, {Artist: "Tycho", Track: "Awake", Match: 0.4}}
	if err := store.SaveSimilar(ctx, db, "track", key, items); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveSimilar(ctx, db, "track", key, items[1:]); err != nil {
		t.Fatal(err)
	}
	got, err := store.CachedSimilar(ctx, db, "track", key)
	if err != nil || len(got) != 1 || got[0] != items[1] {
		t.Fatalf("cached = %+v, %v", got, err)
	}
	if got, _ := store.CachedSimilar(ctx, db, "artist", key); len(got) != 0 {
		t.Fatalf("kinds not separate: %+v", got)
	}
}

func TestTopTagsMergeLastfmAndSpotify(t *testing.T) {
	ctx := context.Background()
	db := openTemp(t)
	seed(t, db)
	exec(t, db, `UPDATE artists SET genres = '["funk"]' WHERE id = ?`, fakespotify.ArtistKhruangbin)
	exec(t, db, `INSERT INTO top_items (kind, range, rank, item_id, captured_at) VALUES ('artist', 'medium_term', 1, ?, 'a')`, fakespotify.ArtistKhruangbin)
	recordCaptures(t, db)
	if err := store.SaveArtistTags(ctx, db, "khruangbin", []store.TagCount{{Name: "psychedelic", Count: 100}, {Name: "funk", Count: 50}}); err != nil {
		t.Fatal(err)
	}
	tags, err := store.TopTags(ctx, db, "medium_term", 0, "")
	if err != nil || len(tags.Items) != 2 {
		t.Fatalf("tags = %+v, %v", tags, err)
	}
	for _, tg := range tags.Items {
		switch tg.Tag {
		case "funk":
			if tg.Score != 1 || strings.Join(tg.Sources, ",") != "lastfm,spotify" {
				t.Errorf("funk = %+v (the larger weight should win)", tg)
			}
		case "psychedelic":
			if tg.Score != 1 || strings.Join(tg.Sources, ",") != "lastfm" {
				t.Errorf("psychedelic = %+v", tg)
			}
		}
	}
}

func TestDefaultSeeds(t *testing.T) {
	ctx := context.Background()
	db := openTemp(t)
	seed(t, db)
	seeds, err := store.DefaultSeeds(ctx, db, false, 5)
	if err != nil || len(seeds) == 0 || seeds[0].Artist != "Khruangbin" || seeds[0].Weight != 1 {
		t.Fatalf("fallback artist seeds = %+v, %v", seeds, err)
	}
	tracks, err := store.DefaultSeeds(ctx, db, true, 5)
	if err != nil || len(tracks) == 0 || tracks[0].Track != "Texas Sun" || tracks[0].Artist != "Khruangbin" {
		t.Fatalf("fallback track seeds = %+v, %v", tracks, err)
	}
	exec(t, db, `INSERT INTO top_items (kind, range, rank, item_id, captured_at) VALUES
		('artist', 'short_term', 1, ?1, 'a'), ('artist', 'medium_term', 1, ?2, 'a'), ('artist', 'medium_term', 2, ?1, 'a'),
		('artist', 'long_term', 1, ?3, 'a')`, fakespotify.ArtistLeon, fakespotify.ArtistBonobo, fakespotify.ArtistPharoah)
	recordCaptures(t, db)
	seeds, err = store.DefaultSeeds(ctx, db, false, 5)
	if err != nil || len(seeds) != 2 || seeds[0].Artist != "Leon Bridges" || seeds[0].Weight != 1 || seeds[1].Artist != "Bonobo" || seeds[1].Weight != 0.8 {
		t.Fatalf("top seeds = %+v, %v", seeds, err)
	}
}
