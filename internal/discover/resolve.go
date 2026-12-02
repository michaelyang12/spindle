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
	Year       string `json:"year,omitempty"`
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
	bracketed = regexp.MustCompile(`\([^)]*\)|\[[^\]]*\]`)
	nonWord   = regexp.MustCompile(`[^\p{L}\p{N}]+`)
	versionRe = regexp.MustCompile(`\b(live|remix|mix|edit|karaoke|instrumental|acoustic|cover|demo|sped up|slowed)\b`)
)

// normTitle reduces a title to its core words: folded, without bracketed
// parts or a " - Remastered 2011" style suffix, punctuation as spaces.
func normTitle(s string) string {
	s = store.Fold(s)
	if i := strings.Index(s, " - "); i > 0 {
		s = s[:i]
	}
	s = bracketed.ReplaceAllString(s, " ")
	s = strings.ReplaceAll(s, "&", " and ")
	return strings.Join(strings.Fields(nonWord.ReplaceAllString(s, " ")), " ")
}

func normName(s string) string {
	s = strings.ReplaceAll(store.Fold(s), "&", " and ")
	s = strings.TrimPrefix(strings.Join(strings.Fields(nonWord.ReplaceAllString(s, " ")), " "), "the ")
	return s
}

func quality(artist, title, gotTitle string, gotArtists []string) string {
	titleOK := normTitle(title) == normTitle(gotTitle) && normTitle(title) != ""
	artistOK := false
	for _, a := range gotArtists {
		if normName(a) == normName(artist) {
			artistOK = true
		}
	}
	// A live or remixed version the query did not ask for, or the original
	// when it asked for a version, is only close.
	got, want := versionRe.FindString(store.Fold(gotTitle)), versionRe.FindString(store.Fold(title))
	unasked := got != "" && !strings.Contains(store.Fold(title), got) || want != "" && !strings.Contains(store.Fold(gotTitle), want)
	switch {
	case titleOK && artistOK && !unasked:
		return Exact
	case titleOK && artistOK, titleOK && artist == "",
		artistOK && strings.Contains(normTitle(gotTitle), normTitle(title)) && normTitle(title) != "":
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
