package discover

import (
	"context"
	"regexp"
	"slices"
	"strings"

	"github.com/michaelyang12/spindle/internal/spotify"
	"github.com/michaelyang12/spindle/internal/store"
)

// Match qualities, best first.
const (
	Exact = "exact" // title and an artist match after normalization
	Close = "close" // title matches, or a version (live, remix) of it
	Weak  = "weak"  // only what Spotify's search ranked
)

type Match struct {
	URI        string `json:"uri"`
	ID         string `json:"id"`
	Name       string `json:"name"`
	Artists    string `json:"artists"`
	Album      string `json:"album"`
	Year       string `json:"year"`
	DurationMS int    `json:"duration_ms"`
	Quality    string `json:"quality"`
	Source     string `json:"source"`
}

type Resolution struct {
	Query        string  `json:"query"`
	Artist       string  `json:"artist"`
	Title        string  `json:"title"`
	Best         *Match  `json:"best"`
	Alternatives []Match `json:"alternatives"`
}

type Resolver struct {
	DB  store.Querier
	API *spotify.Client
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

// Resolve finds the catalog track for "artist - title": in the library if it
// is there, otherwise through Spotify search (at most two requests).
func (r *Resolver) Resolve(ctx context.Context, query string) (*Resolution, error) {
	artist, title := SplitQuery(query)
	res := &Resolution{Query: query, Artist: artist, Title: title, Alternatives: []Match{}}
	if artist != "" && r.DB != nil {
		id, ok, err := store.LocalTrackByName(ctx, r.DB, artist, title)
		if err != nil {
			return nil, err
		}
		if ok {
			t, err := store.GetTrack(ctx, r.DB, id)
			if err != nil {
				return nil, err
			}
			names := make([]string, len(t.Artists))
			for i, a := range t.Artists {
				names[i] = a.Name
			}
			res.Best = &Match{URI: t.URI, ID: t.ID, Name: t.Name, Artists: strings.Join(names, ", "), Album: t.Album.Name,
				Year: year(t.ReleaseDate), DurationMS: t.DurationMS, Quality: Exact, Source: "library"}
			return res, nil
		}
	}
	queries := []string{fieldQuery(artist, title)}
	if artist != "" {
		queries = append(queries, strings.TrimSpace(artist+" "+title))
	}
	var found []spotify.Track
	for _, q := range queries {
		tracks, err := r.API.SearchTracks(ctx, q, spotify.SearchPageSize)
		if err != nil {
			return nil, err
		}
		if found = tracks; len(found) > 0 {
			break
		}
	}
	var matches []Match
	for _, t := range found {
		if !t.IsCatalogTrack() {
			continue
		}
		names := make([]string, len(t.Artists))
		for i, a := range t.Artists {
			names[i] = a.Name
		}
		matches = append(matches, Match{
			URI: spotify.TrackURI(t.ID), ID: t.ID, Name: t.Name, Artists: strings.Join(names, ", "), Album: t.Album.Name,
			Year: year(t.Album.ReleaseDate), DurationMS: t.DurationMS, Quality: quality(artist, title, t.Name, names), Source: "spotify",
		})
	}
	rank := map[string]int{Exact: 0, Close: 1, Weak: 2}
	slices.SortStableFunc(matches, func(a, b Match) int { return rank[a.Quality] - rank[b.Quality] })
	if len(matches) > 0 {
		res.Best = &matches[0]
		res.Alternatives = matches[1:]
	}
	return res, nil
}

func fieldQuery(artist, title string) string {
	clean := func(s string) string { return strings.Join(strings.Fields(strings.ReplaceAll(s, `"`, " ")), " ") }
	q := `track:"` + clean(title) + `"`
	if artist != "" {
		q += ` artist:"` + clean(artist) + `"`
	}
	return q
}

var (
	nonWord = regexp.MustCompile(`[^\p{L}\p{N}]+`)
	// artistSep splits a query's "A & B" or "A, B feat. C" artist list.
	artistSep = regexp.MustCompile(`(?i)\s*(,|&|\bfeat\.?|\bft\.?|\bfeaturing\b|\bwith\b)\s*`)
)

func normName(s string) string {
	s = strings.ReplaceAll(store.Fold(s), "&", " and ")
	s = strings.TrimPrefix(strings.Join(strings.Fields(nonWord.ReplaceAllString(s, " ")), " "), "the ")
	return s
}

// quality grades a search result against the query: exact when the core
// title, an artist and the version words (live, remix, ...) all match; close
// when the title matches apart from version words, or the query gave no
// artist; weak otherwise.
func quality(artist, title, gotTitle string, gotArtists []string) string {
	want, got := store.NormTitle(title), store.NormTitle(gotTitle)
	if want == "" {
		return Weak
	}
	artistOK := false
	for _, want := range append([]string{artist}, artistSep.Split(artist, -1)...) {
		for _, a := range gotArtists {
			if n := normName(a); n != "" && n == normName(want) {
				artistOK = true
			}
		}
	}
	sameVersions := slices.Equal(store.TitleVersions(title), store.TitleVersions(gotTitle))
	core := store.StripVersions(want)
	switch {
	case want == got && artistOK && sameVersions:
		return Exact
	case (want == got || core != "" && core == store.StripVersions(got)) && (artistOK || artist == ""):
		return Close
	}
	return Weak
}

func year(date string) string {
	if len(date) >= 4 {
		return date[:4]
	}
	return ""
}
