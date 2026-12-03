package match

import (
	"regexp"
	"slices"
	"strings"
)

// Title forms (docs/contract/matching.md#title-forms).

var (
	brackets    = regexp.MustCompile(`\([^()]*\)|\[[^\[\]]*\]`)
	ordinalYear = regexp.MustCompile(`^\d+(st|nd|rd|th|s)?$`)
	featWords   = []string{"feat", "ft", "featuring", "with"}
	edWords     = []string{"remaster", "remastered", "remasters", "remastering", "deluxe", "edition", "expanded",
		"anniversary", "bonus", "track", "version", "single", "album", "mono", "stereo", "original", "digital",
		"reissue", "special", "year", "the", "and"}
)

// isEdition reports whether a segment (a bracketed part, or a part after a
// " - " other than the first) only marks an edition: it credits featured
// artists, or every word is an edition word, an ordinal or a year.
func isEdition(segment string) bool {
	words := strings.Fields(Key(segment))
	if len(words) > 0 && slices.Contains(featWords, words[0]) {
		return true
	}
	for _, w := range words {
		if !slices.Contains(edWords, w) && !ordinalYear.MatchString(w) {
			return false
		}
	}
	return true
}

// EditionKey is the match key of a title without its edition segments, so
// "Something - Remastered 2009" and "Texas Sun (feat. Leon Bridges)" equal
// their base titles while "Kerala - Live" does not.
func EditionKey(title string) string {
	parts := strings.Split(title, " - ")
	var kept []string
	for i, p := range parts {
		p = brackets.ReplaceAllStringFunc(p, func(b string) string {
			if isEdition(b[1 : len(b)-1]) {
				return " "
			}
			return b
		})
		if i > 0 && isEdition(p) {
			continue
		}
		kept = append(kept, p)
	}
	return Key(strings.Join(kept, " "))
}

// RootKey is the match key of a title without any bracketed part and
// without everything from its first " - ": what every version shares.
func RootKey(title string) string {
	base, _, _ := strings.Cut(title, " - ")
	return Key(brackets.ReplaceAllString(base, " "))
}

// Interpretation is one reading of a track or album query: the artists it
// names and the title.
type Interpretation struct {
	Artists []string
	Title   string
}

// artistSep separates the artists of an artist part: "A, B", "A & B",
// "A feat. B", "A ft B", "A featuring B", "A with B".
var artistSep = regexp.MustCompile(`(?i)\s*(?:,|&|\bfeat\b\.?|\bft\b\.?|\bfeaturing\b|\bwith\b)\s*`)

// SplitArtists splits an artist part at its separators, dropping empty
// names.
func SplitArtists(part string) []string {
	var out []string
	for _, a := range artistSep.Split(part, -1) {
		if a = strings.TrimSpace(a); a != "" {
			out = append(out, a)
		}
	}
	return out
}

// Interpretations reads a track or album query every way it can be read:
// the whole string as the title; then, for each " - " from the left, the
// text before as the artist part (whole, and split when it names several
// artists) and the text after as the title.
func Interpretations(raw string) []Interpretation {
	raw = strings.TrimSpace(raw)
	out := []Interpretation{{Artists: []string{}, Title: raw}}
	for i := 0; ; {
		j := strings.Index(raw[i:], " - ")
		if j < 0 {
			return out
		}
		at := i + j
		artist, title := strings.TrimSpace(raw[:at]), strings.TrimSpace(raw[at+3:])
		i = at + 3
		if artist == "" || title == "" {
			continue
		}
		out = append(out, Interpretation{Artists: []string{artist}, Title: title})
		if split := SplitArtists(artist); len(split) > 1 {
			out = append(out, Interpretation{Artists: split, Title: title})
		}
	}
}

// Tokens are the words of a key.
func Tokens(key string) []string { return strings.Fields(key) }

// PrefixOf reports whether every query token is a prefix of some token of
// text: words match at their start only, so "art" matches "artist" but not
// "heart".
func PrefixOf(query, text []string) bool {
	if len(query) == 0 {
		return false
	}
	for _, q := range query {
		if !slices.ContainsFunc(text, func(t string) bool { return strings.HasPrefix(t, q) }) {
			return false
		}
	}
	return true
}
