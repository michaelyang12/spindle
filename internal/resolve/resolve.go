// Package resolve is the Spotify fallback of the resolve command: a catalog
// search for one query, its results scored by the match rules
// (docs/contract/matching.md) as source "spotify" candidates.
package resolve

import (
	"context"
	"strings"
	"time"

	"github.com/michaelyang12/spindle/internal/contract"
	"github.com/michaelyang12/spindle/internal/match"
	"github.com/michaelyang12/spindle/internal/spotify"
	"github.com/michaelyang12/spindle/internal/store"
)

// Searcher is the part of the Spotify client a search needs.
type Searcher interface {
	SearchTracks(ctx context.Context, query string, limit int) ([]spotify.Track, error)
}

// SplitQuery splits "artist - title" at the first " - ". Without one, the
// whole query is the title.
func SplitQuery(q string) (artist, title string) {
	q = strings.TrimSpace(q)
	if a, t, ok := strings.Cut(q, " - "); ok {
		return strings.TrimSpace(a), strings.TrimSpace(t)
	}
	return "", q
}

// Queries are the Spotify searches for raw, tried in order until one
// returns tracks: a field query, then for "artist - title" the plain words.
func Queries(raw string) []string {
	artist, title := SplitQuery(raw)
	out := []string{fieldQuery(artist, title)}
	if artist != "" {
		out = append(out, strings.TrimSpace(artist+" "+title))
	}
	return out
}

// Search runs the searches for raw (at most two requests) and scores each
// catalog track it returns. Tracks whose IDs are in skip (already library
// candidates) are left out. now stamps retrieved_at.
func Search(ctx context.Context, api Searcher, raw string, skip map[string]bool, now time.Time) ([]store.Scored, error) {
	var found []spotify.Track
	for _, q := range Queries(raw) {
		tracks, err := api.SearchTracks(ctx, q, spotify.SearchPageSize)
		if err != nil {
			return nil, err
		}
		if found = tracks; len(found) > 0 {
			break
		}
	}
	parsed := match.ParseName(raw, true)
	at := contract.Time(now)
	var out []store.Scored
	for i, t := range found {
		if !t.IsCatalogTrack() || skip[t.ID] {
			continue
		}
		rank := i
		out = append(out, store.Scored{Kind: "track", ID: t.ID, NameKey: match.Key(t.Name), Result: score(parsed, t),
			Source: "spotify", SourceRank: &rank, RetrievedAt: &at, Entity: entity(t)})
	}
	return out, nil
}

// score classifies a search result against the query; a result the rules
// do not match is fuzzy, scored by the words of its title and artists it
// shares with the query.
func score(q match.Query, t spotify.Track) match.Result {
	names := make([]string, len(t.Artists))
	for i, a := range t.Artists {
		names[i] = a.Name
	}
	if r, ok := match.Classify(q, match.Candidate{Kind: "track", Name: t.Name, Artists: names, Album: t.Album.Name}); ok {
		return r
	}
	return match.Result{Type: match.Fuzzy, Score: match.FuzzyScore(q.Tokens, match.Tokens(match.Key(t.Name+" "+strings.Join(names, " ")))),
		Fields: []string{}}
}

// entity is a search result as a track candidate: not in the library, so
// not saved and with no affinity.
func entity(t spotify.Track) contract.TrackEntity {
	artists := make([]contract.ArtistRef, len(t.Artists))
	for i, a := range t.Artists {
		artists[i] = contract.NewArtistRef(a.ID, a.Name)
	}
	year := 0
	if d := t.Album.ReleaseDate; len(d) >= 4 {
		for _, c := range d[:4] {
			year = year*10 + int(c-'0')
		}
	}
	album := contract.NewAlbumBrief(t.Album.ID, t.Album.Name, year)
	ref := contract.TrackRef{Type: "track", ID: t.ID, URI: spotify.TrackURI(t.ID), Name: t.Name, Artists: artists, Album: &album}
	if t.DurationMS > 0 {
		d := t.DurationMS
		ref.DurationMS = &d
	}
	return contract.TrackEntity{TrackRef: ref}
}

func fieldQuery(artist, title string) string {
	clean := func(s string) string { return strings.Join(strings.Fields(strings.ReplaceAll(s, `"`, " ")), " ") }
	q := `track:"` + clean(title) + `"`
	if artist != "" {
		q += ` artist:"` + clean(artist) + `"`
	}
	return q
}
