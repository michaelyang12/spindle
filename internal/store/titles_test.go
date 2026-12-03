package store_test

import (
	"context"
	"testing"

	"github.com/michaelyang12/spindle/internal/fakespotify"
	"github.com/michaelyang12/spindle/internal/store"
)

func TestNameKeysAndLocalTrackByName(t *testing.T) {
	ctx := context.Background()
	db := openTemp(t)
	seed(t, db)
	var key string
	if err := db.QueryRow(`SELECT name_key FROM tracks WHERE id = ?`, fakespotify.TrackMaria).Scan(&key); err != nil || key != "maria tambien" {
		t.Fatalf("track name_key = %q, %v", key, err)
	}
	id, ok, err := store.LocalTrackByName(ctx, db, "KHRUANGBIN", "maría también")
	if err != nil || !ok || id != fakespotify.TrackMaria {
		t.Fatalf("local track = %q %v %v", id, ok, err)
	}
	if _, ok, _ := store.LocalTrackByName(ctx, db, "Bonobo", "Maria También"); ok {
		t.Fatal("matched a title under the wrong artist")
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
