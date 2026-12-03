package resolve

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
	URI  string `json:"uri"`
	ID   string `json:"id"`
	Name string `json:"name"`
	// Artists are the track's artists in credit order, as in spindle find.
	Artists    []store.Ref `json:"artists"`
	Album      store.Ref   `json:"album"`
	Year       string      `json:"year"`
	DurationMS int         `json:"duration_ms"`
	Quality    string      `json:"quality"`
	Source     string      `json:"source"`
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

// ResolveLibrary finds "artist - title" in the library; ok is false when it
// is not there (or the query has no artist).
func (r *Resolver) ResolveLibrary(ctx context.Context, query string) (*Resolution, bool, error) {
	artist, title := SplitQuery(query)
	res := &Resolution{Query: query, Artist: artist, Title: title, Alternatives: []Match{}}
	if artist == "" || r.DB == nil {
		return res, false, nil
	}
	id, ok, err := store.LocalTrackByName(ctx, r.DB, artist, title)
	if err != nil || !ok {
		return res, false, err
	}
	t, err := store.GetTrack(ctx, r.DB, id)
	if err != nil {
		return nil, false, err
	}
	res.Best = &Match{URI: t.URI, ID: t.ID, Name: t.Name, Artists: t.Artists, Album: t.Album,
		Year: year(t.ReleaseDate), DurationMS: t.DurationMS, Quality: Exact, Source: "library"}
	return res, true, nil
}

// Resolve finds the catalog track for "artist - title": in the library if it
// is there, otherwise through Spotify search (at most two requests).
func (r *Resolver) Resolve(ctx context.Context, query string) (*Resolution, error) {
	res, ok, err := r.ResolveLibrary(ctx, query)
	if err != nil || ok {
		return res, err
	}
	artist, title := res.Artist, res.Title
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
		refs := make([]store.Ref, len(t.Artists))
		for i, a := range t.Artists {
			names[i] = a.Name
			refs[i] = store.Ref{ID: a.ID, Name: a.Name}
		}
		matches = append(matches, Match{
			URI: spotify.TrackURI(t.ID), ID: t.ID, Name: t.Name, Artists: refs, Album: store.Ref{ID: t.Album.ID, Name: t.Album.Name},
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

// quality grades a search result against the query: exact when the title
// (apart from edition notes such as "- Remastered") and the artist match;
// close when it is another version of the title (live, Taylor's Version,
// part 2) by the artist, or the query gave no artist; weak otherwise.
func quality(artist, title, gotTitle string, gotArtists []string) string {
	want, got := store.TitleKey(title), store.TitleKey(gotTitle)
	if want == "" {
		return Weak
	}
	artistOK := artistMatches(artist, gotArtists)
	core := store.StripVersions(store.CoreTitle(title))
	switch {
	case want == got && artistOK:
		return Exact
	case (want == got || core != "" && core == store.StripVersions(store.CoreTitle(gotTitle))) && (artistOK || artist == ""):
		return Close
	}
	return Weak
}

// artistMatches reports whether the query's artist is one of the result's,
// or, for "A & B" or "A, B feat. C" queries, every one of them is.
func artistMatches(artist string, got []string) bool {
	norms := make([]string, 0, len(got))
	for _, a := range got {
		if n := normName(a); n != "" {
			norms = append(norms, n)
		}
	}
	if n := normName(artist); n != "" && slices.Contains(norms, n) {
		return true
	}
	parts := artistSep.Split(artist, -1)
	if len(parts) < 2 {
		return false
	}
	for _, p := range parts {
		if n := normName(p); n == "" || !slices.Contains(norms, n) {
			return false
		}
	}
	return true
}

func year(date string) string {
	if len(date) >= 4 {
		return date[:4]
	}
	return ""
}
