package match

import (
	"math"
	"slices"
)

// Match types (docs/contract/matching.md#match-types).
const (
	ID          = "id"
	PlanRef     = "plan_ref"
	Exact       = "exact"
	Alias       = "alias"
	Renamed     = "renamed"
	Edition     = "edition"
	Version     = "version"
	Prefix      = "prefix"
	Word        = "word"
	Stem        = "stem"
	Typo        = "typo"
	Description = "description"
	Fuzzy       = "fuzzy"
)

var ranks = map[string]int{
	ID: 1, PlanRef: 1, Exact: 2, Alias: 3, Renamed: 3, Edition: 4, Version: 5, Prefix: 6,
	Word: 7, Stem: 7, Typo: 7, Description: 7, Fuzzy: 8,
}

// Rank is a match type's rank; lower is better.
func Rank(matchType string) int { return ranks[matchType] }

// Accepted reports whether a match type can make a lookup unique.
func Accepted(matchType string) bool {
	return slices.Contains([]string{ID, PlanRef, Exact, Alias, Renamed, Edition}, matchType)
}

// Round3 rounds a score to 3 decimals.
func Round3(f float64) float64 { return math.Round(f*1000) / 1000 }

// PrefixScore is a prefix match's score: better the more of the name the
// query covers.
func PrefixScore(queryTokens, nameTokens int) float64 {
	cover := 1.0
	if nameTokens > 0 {
		cover = math.Min(1, float64(queryTokens)/float64(nameTokens))
	}
	return Round3(0.4 + 0.2*cover)
}

// FuzzyScore scores a search result sharing some tokens with the query.
func FuzzyScore(query, name []string) float64 {
	union := map[string]bool{}
	shared := 0
	for _, t := range query {
		union[t] = true
	}
	for _, t := range name {
		if union[t] {
			shared++
		}
		union[t] = true
	}
	if len(union) == 0 {
		return 0
	}
	return Round3(0.2 * float64(shared) / float64(len(union)))
}

// Query is a parsed name query.
type Query struct {
	Raw     string
	Key     string
	Tokens  []string
	Interps []Interpretation
}

// ParseName parses a name query; titled says the lookup type has titles and
// credits (tracks, albums), so it is read under every interpretation.
func ParseName(raw string, titled bool) Query {
	q := Query{Raw: raw, Key: Key(raw)}
	q.Tokens = Tokens(q.Key)
	if titled {
		q.Interps = Interpretations(raw)
	}
	return q
}

// Candidate is what classification needs to know about an entity.
type Candidate struct {
	Kind    string   // track, album, artist, playlist
	Name    string   // title or name
	Artists []string // credited artists, in order (tracks, albums)
	Album   string   // a track's album name
}

// Result is how a candidate matched.
type Result struct {
	Type   string
	Score  float64
	Fields []string
}

// Classify finds the best way q matches c, if any.
func Classify(q Query, c Candidate) (Result, bool) {
	switch c.Kind {
	case "track", "album":
		return classifyTitled(q, c)
	case "artist":
		if q.Key != "" && ArtistKey(q.Raw) == ArtistKey(c.Name) {
			return Result{Exact, 1, []string{"name"}}, true
		}
	default:
		if q.Key != "" && q.Key == Key(c.Name) {
			return Result{Exact, 1, []string{"name"}}, true
		}
	}
	return prefix(q, c)
}

func classifyTitled(q Query, c Candidate) (Result, bool) {
	credited := make([]string, len(c.Artists))
	for i, a := range c.Artists {
		credited[i] = ArtistKey(a)
	}
	name, edition, root := Key(c.Name), EditionKey(c.Name), RootKey(c.Name)
	best, found := Result{}, false
	for _, in := range q.Interps {
		fields, ok := artistFields(in.Artists, credited)
		if !ok {
			continue
		}
		title := Key(in.Title)
		var r Result
		switch {
		case title == "":
			continue
		case title == name:
			r = Result{Exact, 1, append([]string{"name"}, fields...)}
		case EditionKey(in.Title) == edition:
			r = Result{Edition, 0.9, append([]string{"name"}, fields...)}
		case RootKey(in.Title) != "" && RootKey(in.Title) == root:
			r = Result{Version, 0.7, append([]string{"name"}, fields...)}
		default:
			continue
		}
		if !found || Rank(r.Type) < Rank(best.Type) {
			best, found = r, true
		}
	}
	if found {
		return best, true
	}
	return prefix(q, c)
}

// artistFields checks that every named artist is credited (by artist key)
// and returns the credits matched, as artists/<i>.
func artistFields(named, credited []string) ([]string, bool) {
	var fields []string
	for _, n := range named {
		i := slices.Index(credited, ArtistKey(n))
		if i < 0 {
			return nil, false
		}
		f := "artists/" + itoa(i)
		if !slices.Contains(fields, f) {
			fields = append(fields, f)
		}
	}
	return fields, true
}

// prefix matches when every query token starts a word of the candidate's
// searchable text: its name, credited artists and (tracks) album name.
func prefix(q Query, c Candidate) (Result, bool) {
	nameTokens := Tokens(Key(c.Name))
	text := slices.Clone(nameTokens)
	var fields []string
	if anyPrefix(q.Tokens, nameTokens) {
		fields = append(fields, "name")
	}
	for i, a := range c.Artists {
		t := Tokens(Key(a))
		text = append(text, t...)
		if anyPrefix(q.Tokens, t) {
			fields = append(fields, "artists/"+itoa(i))
		}
	}
	if c.Album != "" {
		t := Tokens(Key(c.Album))
		text = append(text, t...)
		if anyPrefix(q.Tokens, t) {
			fields = append(fields, "album/name")
		}
	}
	if !PrefixOf(q.Tokens, text) {
		return Result{}, false
	}
	return Result{Prefix, PrefixScore(len(q.Tokens), len(nameTokens)), fields}, true
}

// anyPrefix reports whether some query token starts some word of text.
func anyPrefix(query, text []string) bool {
	for _, q := range query {
		for _, t := range text {
			if len(t) >= len(q) && t[:len(q)] == q {
				return true
			}
		}
	}
	return false
}

func itoa(i int) string {
	if i < 10 {
		return string(rune('0' + i))
	}
	return itoa(i/10) + itoa(i%10)
}
