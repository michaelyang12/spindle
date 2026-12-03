package store

import (
	"regexp"
	"strings"
)

var (
	bracketPart = regexp.MustCompile(`\s*[(\[]([^)\]]*)[)\]]`)
	nonWord     = regexp.MustCompile(`[^\p{L}\p{N}']+`)
	ordinal     = regexp.MustCompile(`^\d+(st|nd|rd|th|s)?$`)
	// noiseWords mark a title segment that names an edition of the same
	// recording, not a different one.
	noiseWords = map[string]bool{
		"remaster": true, "remastered": true, "remasters": true, "remastering": true, "deluxe": true, "edition": true,
		"expanded": true, "anniversary": true, "bonus": true, "track": true, "version": true, "single": true, "album": true,
		"mono": true, "stereo": true, "original": true, "digital": true, "reissue": true, "special": true, "year": true,
		"from": true, "the": true, "and": true, "&": true,
	}
	featWords = map[string]bool{"feat": true, "ft": true, "featuring": true, "with": true}
)

// isNoise reports whether a title segment (a bracketed part or a " - "
// suffix) only names an edition (remaster, year, mono, single version) or
// featured artists.
func isNoise(seg string) bool {
	words := strings.Fields(nonWord.ReplaceAllString(strings.ToLower(seg), " "))
	if len(words) == 0 {
		return true
	}
	if featWords[words[0]] {
		return true
	}
	for _, w := range words {
		if !noiseWords[w] && !ordinal.MatchString(w) {
			return false
		}
	}
	return true
}

// CleanTitle drops edition and featuring segments ("- Remastered 2011",
// "(feat. X)", "[Mono]") from a title, keeping its case and anything that
// may be a different recording ("- Live", "(Taylor's Version)", "- Part 2").
func CleanTitle(s string) string {
	s = bracketPart.ReplaceAllStringFunc(s, func(m string) string {
		if isNoise(bracketPart.FindStringSubmatch(m)[1]) {
			return ""
		}
		return m
	})
	parts := strings.Split(s, " - ")
	out := parts[:1]
	for _, p := range parts[1:] {
		if !isNoise(p) {
			out = append(out, p)
		}
	}
	return strings.TrimSpace(strings.Join(out, " - "))
}

// TitleKey is a title's identity for matching recordings: CleanTitle,
// folded, "&" as "and", punctuation as spaces.
func TitleKey(s string) string {
	return normWords(CleanTitle(Fold(s)))
}

func normWords(s string) string {
	s = strings.ReplaceAll(s, "&", " and ")
	return strings.Join(strings.Fields(nonWord.ReplaceAllString(strings.ReplaceAll(s, "'", ""), " ")), " ")
}
