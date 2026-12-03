// Package match computes match keys (docs/contract/matching.md).
package match

import (
	"strings"
	"unicode"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

// KeyVersion is the version of the match key Key computes.
const KeyVersion = 2

var fold = cases.Fold()

var translit = strings.NewReplacer(
	"ø", "o", "æ", "ae", "œ", "oe", "ł", "l", "đ", "d", "ð", "d", "þ", "th", "ı", "i",
)

// quotes are removed outright, so "Don't" and "Dont" compare equal.
const quotes = "'’‘ʼ`´\"“”„«»‹›"

// Key is the match key of s: NFKC, case folded, marks stripped,
// transliterated, quotes removed, "&" read as "and", every other
// non-alphanumeric character a space, spaces collapsed.
func Key(s string) string {
	s = norm.NFKC.String(s)
	s = fold.String(s)
	s = norm.NFD.String(s)
	s = strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Mn, r) || strings.ContainsRune(quotes, r) {
			return -1
		}
		return r
	}, s)
	s = translit.Replace(s)
	s = strings.ReplaceAll(s, "&", " and ")
	s = strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			return r
		}
		return ' '
	}, s)
	return strings.Join(strings.Fields(s), " ")
}

// ArtistKey is Key with one leading "the " removed when something follows
// it, so "The Beatles" and "Beatles" compare equal.
func ArtistKey(s string) string {
	k := Key(s)
	if rest, ok := strings.CutPrefix(k, "the "); ok {
		return rest
	}
	return k
}
