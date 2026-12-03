package store

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"github.com/michaelyang12/spindle/internal/contract"
	"math"
	"slices"
	"strings"
	"unicode/utf8"
)

// UnknownTagError lists tags that are neither vocabulary tags nor aliases,
// with the closest known tags for each.
type UnknownTagError struct {
	Tags        []string
	Suggestions map[string][]string
	// Matches holds each tag's match result, its suggestions as candidates.
	Matches map[string]*contract.MatchResult
}

func (e *UnknownTagError) Error() string {
	return fmt.Sprintf("not in the tag vocabulary: %s", strings.Join(e.Tags, ", "))
}

// ResolvedTag is a vocabulary tag named directly, through an alias or
// through a renamed tag.
type ResolvedTag struct {
	Name  string
	Kind  string
	Given string
	// MatchType is how Given reached the tag: exact, alias, or renamed
	// (through a rename chain).
	MatchType string
}

// Ref is the tag as a contract TagRef.
func (t ResolvedTag) Ref() contract.TagRef { return contract.TagRef{Tag: t.Name, Kind: t.Kind} }

// VocabMatch is the unique match of a vocabulary lookup: given resolved to
// the tag through matchType.
func VocabMatch(ctx context.Context, q Querier, given, tag, matchType string) (*contract.MatchResult, error) {
	e := contract.TagEntity{Type: "tag", Tag: tag}
	var desc sql.NullString
	if err := q.QueryRowContext(ctx, `SELECT kind, description FROM tag_vocab WHERE name = ?`, tag).Scan(&e.Kind, &desc); err != nil {
		return nil, err
	}
	if desc.Valid {
		e.Description = &desc.String
	}
	top := contract.Candidate{Rank: 1, Score: 1, MatchType: matchType, MatchedFields: []string{"tag"}, Source: "vocab", Entity: e}
	m := EmptyMatch("tag", given, false)
	m.Status, m.Top = "unique", &top
	m.Candidates = contract.Complete([]contract.Candidate{top}, candidateOrder)
	return m, nil
}

// resolveTag follows aliases and renames from a normalized name to a live
// tag.
func resolveTag(ctx context.Context, q Querier, n string) (ResolvedTag, bool, error) {
	how := "exact"
	for range 8 {
		var r ResolvedTag
		var retired bool
		var next, src string
		err := q.QueryRowContext(ctx, `SELECT v.name, v.kind, v.retired_at IS NOT NULL, coalesce(v.replaced_by, ''), 'tag' FROM tag_vocab v WHERE v.name = ?1
			UNION ALL SELECT v.name, v.kind, v.retired_at IS NOT NULL, coalesce(v.replaced_by, ''), 'alias' FROM tag_alias a JOIN tag_vocab v ON v.name = a.tag WHERE a.alias = ?1
			LIMIT 1`, n).Scan(&r.Name, &r.Kind, &retired, &next, &src)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return ResolvedTag{}, false, nil
		case err != nil:
			return ResolvedTag{}, false, err
		}
		if src == "alias" && how == "exact" {
			how = "alias"
		}
		switch {
		case !retired:
			r.MatchType = how
			return r, true, nil
		case next == "":
			return ResolvedTag{}, false, nil
		}
		how, n = "renamed", next
	}
	return ResolvedTag{}, false, nil
}

// LookupTags maps names, aliases and renamed tags to vocabulary tags, in
// order and without duplicates. Unknown names fail together in an
// *UnknownTagError.
func LookupTags(ctx context.Context, q Querier, names []string) ([]ResolvedTag, error) {
	var out []ResolvedTag
	var unknown []string
	for _, given := range names {
		n, err := storedName(ctx, q, given)
		if err != nil {
			return nil, err
		}
		if n == NormalizeTag(given) {
			if err := checkTagName("tag", n); err != nil {
				return nil, err
			}
		}
		r, ok, err := resolveTag(ctx, q, n)
		if err != nil {
			return nil, err
		}
		if !ok {
			if !slices.Contains(unknown, n) {
				unknown = append(unknown, n)
			}
			continue
		}
		r.Given = given
		if !slices.ContainsFunc(out, func(x ResolvedTag) bool { return x.Name == r.Name }) {
			out = append(out, r)
		}
	}
	if len(unknown) > 0 {
		ue := &UnknownTagError{Tags: unknown, Suggestions: map[string][]string{}, Matches: map[string]*contract.MatchResult{}}
		for _, u := range unknown {
			sug, err := suggest(ctx, q, u)
			if err != nil {
				return nil, err
			}
			ue.Suggestions[u] = sug
			if ue.Matches[u], err = tagMatch(ctx, q, u); err != nil {
				return nil, err
			}
		}
		return nil, ue
	}
	return out, nil
}

// suggest returns up to three live tags close to an unknown word: by name or
// alias (equal, a whole word of it, a stem such as funky/funk, or a likely
// typo), then by a phrase of a tag's description ("upbeat" for high).
func suggest(ctx context.Context, q Querier, u string) ([]string, error) {
	cands, err := suggestions(ctx, q, u)
	if err != nil {
		return nil, err
	}
	sug := []string{}
	for _, c := range cands {
		sug = append(sug, c.tag)
	}
	return sug, nil
}

// suggestion is a live tag close to an unknown word; how is the match type
// (word, stem, typo or description) and dist its distance.
type suggestion struct {
	tag  string
	how  string
	dist int
}

// suggestions are the (at most three) suggestions for u, nearest first.
func suggestions(ctx context.Context, q Querier, u string) ([]suggestion, error) {
	rows, err := q.QueryContext(ctx, `SELECT name, name, 0 FROM tag_vocab WHERE retired_at IS NULL
		UNION ALL SELECT a.alias, a.tag, 0 FROM tag_alias a JOIN tag_vocab v ON v.name = a.tag WHERE v.retired_at IS NULL
		UNION ALL SELECT description, name, 1 FROM tag_vocab WHERE retired_at IS NULL AND description IS NOT NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var cands []suggestion
	for rows.Next() {
		var word, tag string
		var isDesc bool
		if err := rows.Scan(&word, &tag, &isDesc); err != nil {
			return nil, err
		}
		if isDesc {
			for _, phrase := range strings.Split(word, ",") {
				if NormalizeTag(phrase) == u {
					cands = append(cands, suggestion{tag, "description", 3})
				}
			}
			continue
		}
		if d, ok := closeness(u, word); ok {
			cands = append(cands, suggestion{tag, suggestionKind(u, word), d})
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	slices.SortStableFunc(cands, func(a, b suggestion) int { return cmp.Or(a.dist-b.dist, strings.Compare(a.tag, b.tag)) })
	out := []suggestion{}
	for _, c := range cands {
		if !slices.ContainsFunc(out, func(x suggestion) bool { return x.tag == c.tag }) && len(out) < 3 {
			out = append(out, c)
		}
	}
	return out, nil
}

// suggestionKind names how closeness matched u to w.
func suggestionKind(u, w string) string {
	uw, ww := strings.Fields(u), strings.Fields(w)
	switch {
	case u == w || strings.ReplaceAll(u, " ", "") == strings.ReplaceAll(w, " ", ""), containsWords(uw, ww) || containsWords(ww, uw):
		return "word"
	case strings.Contains(w, u) || strings.Contains(u, w):
		return "stem"
	}
	return "typo"
}

// tagMatch is the match result of an unknown tag name: its suggestions as
// candidates (docs/contract/matching.md, tag names).
func tagMatch(ctx context.Context, q Querier, u string) (*contract.MatchResult, error) {
	cands, err := suggestions(ctx, q, u)
	if err != nil {
		return nil, err
	}
	m := EmptyMatch("tag", u, false)
	items := []contract.Candidate{}
	for _, c := range cands {
		e := contract.TagEntity{Type: "tag", Tag: c.tag}
		var desc sql.NullString
		if err := q.QueryRowContext(ctx, `SELECT kind, description FROM tag_vocab WHERE name = ?`, c.tag).Scan(&e.Kind, &desc); err != nil {
			return nil, err
		}
		if desc.Valid {
			e.Description = &desc.String
		}
		field := "tag"
		if c.how == "description" {
			field = "description"
		}
		score := math.Round((0.4-0.05*float64(min(c.dist, 3)))*1000) / 1000
		items = append(items, contract.Candidate{Rank: len(items) + 1, Score: score, MatchType: c.how,
			MatchedFields: []string{field}, Source: "vocab", Entity: e})
	}
	m.Candidates = contract.NewList(items, len(items), 3, 0, candidateOrder)
	return m, nil
}

// closeness scores how near an unknown word u is to a known word w (lower is
// nearer). Equal apart from spaces ("work out") is nearest. Containment
// only counts as a short stem ("funky" and "funk") or by whole words ("deep
// house" and "house", scored below typos), so "mellow" is not "low";
// otherwise the edit distance must be small for the length, word by word
// when both have the same number of words ("trip hop" is not "hip hop"),
// and short words keep their first letter ("punk" is not "funk").
func closeness(u, w string) (int, bool) {
	if u == w || strings.ReplaceAll(u, " ", "") == strings.ReplaceAll(w, " ", "") {
		return 0, true
	}
	uw, ww := strings.Fields(u), strings.Fields(w)
	if containsWords(uw, ww) || containsWords(ww, uw) {
		return 2, true
	}
	short, long := u, w
	if len(short) > len(long) {
		short, long = long, short
	}
	if strings.Contains(long, short) {
		stem := utf8.RuneCountInString(short) >= 4 && strings.HasPrefix(long, short) && utf8.RuneCountInString(long)-utf8.RuneCountInString(short) <= 3
		return 1, stem
	}
	if len(uw) == len(ww) && len(uw) > 1 {
		total := 0
		for i := range uw {
			d, ok := typo(uw[i], ww[i])
			if !ok {
				return 0, false
			}
			total += d
		}
		return total, true
	}
	return typo(u, w)
}

// typo reports whether u may be a misspelling of w, and how far off it is.
func typo(u, w string) (int, bool) {
	d := editDistance(u, w)
	if d == 0 {
		return 0, true
	}
	ur, wr := []rune(u), []rune(w)
	if len(ur) <= 5 && len(wr) > 0 && ur[0] != wr[0] {
		return 0, false
	}
	return d, d <= maxEdits(u)
}

func maxEdits(s string) int {
	if utf8.RuneCountInString(s) <= 5 {
		return 1
	}
	return 2
}

// containsWords reports whether the word sequence sub appears in words.
func containsWords(words, sub []string) bool {
	for i := 0; i+len(sub) <= len(words); i++ {
		if slices.Equal(words[i:i+len(sub)], sub) {
			return true
		}
	}
	return false
}

// editDistance is the Levenshtein distance between a and b, in runes.
func editDistance(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	prev := make([]int, len(rb)+1)
	cur := make([]int, len(rb)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ra); i++ {
		cur[0] = i
		for j := 1; j <= len(rb); j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev, cur = cur, prev
	}
	return prev[len(rb)]
}
