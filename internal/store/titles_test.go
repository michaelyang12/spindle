package store_test

import (
	"testing"

	"github.com/michaelyang12/spindle/internal/fakespotify"
	"github.com/michaelyang12/spindle/internal/store"
)

func TestNameKeys(t *testing.T) {
	db := openTemp(t)
	seed(t, db)
	var key string
	if err := db.QueryRow(`SELECT name_key FROM tracks WHERE id = ?`, fakespotify.TrackMaria).Scan(&key); err != nil || key != "maria tambien" {
		t.Fatalf("track name_key = %q, %v", key, err)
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
