package store

import (
	"context"
	"strings"

	"github.com/michaelyang12/spindle/internal/contract"
	"github.com/michaelyang12/spindle/internal/match"
)

// candidateOrder is the published total order of candidate lists
// (docs/contract/matching.md#total-order).
var candidateOrder = []string{"match_rank", "-score", "source", "-saved", "-affinity", "name_key", "source_rank", "id"}

// NewQuery parses a lookup for its match result. kind "" is any type.
func NewQuery(kind, raw string, byID bool) contract.Query {
	q := contract.Query{Raw: raw, Key: match.Key(raw), MatchKeyVersion: match.KeyVersion}
	switch kind {
	case "track", "artist", "album", "playlist", "tag":
		k := kind
		q.Type = &k
	}
	if byID || (kind != "track" && kind != "album") {
		return q
	}
	q.Interpretations = []contract.Interpretation{{Artists: []string{}, Title: strings.TrimSpace(raw)}}
	if a, t, ok := strings.Cut(raw, " - "); ok {
		q.Interpretations = append(q.Interpretations,
			contract.Interpretation{Artists: []string{strings.TrimSpace(a)}, Title: strings.TrimSpace(t)})
	}
	return q
}

// EmptyMatch is the match result of a lookup that found nothing.
func EmptyMatch(kind, raw string, byID bool) *contract.MatchResult {
	return &contract.MatchResult{Query: NewQuery(kind, raw, byID), Status: "none",
		Candidates: contract.Complete([]contract.Candidate{}, candidateOrder)}
}

// matchOf builds the match result of a name lookup from the candidates it
// found, in their order. exact says they matched the whole name.
func matchOf(ctx context.Context, q Querier, kind, raw string, cands []Candidate, exact bool) (*contract.MatchResult, error) {
	m := EmptyMatch(kind, raw, false)
	mt, score := "prefix", 0.4
	if exact {
		mt, score = "exact", 1.0
		m.Status = "ambiguous"
	}
	items := []contract.Candidate{}
	for _, c := range cands {
		e, ok, err := Entity(ctx, q, kind, c.ID)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		items = append(items, contract.Candidate{Rank: len(items) + 1, Score: score, MatchType: mt,
			MatchedFields: []string{"name"}, Source: "library", Entity: e})
	}
	m.Candidates = contract.NewList(items, len(items), maxCandidates, 0, candidateOrder)
	return m, nil
}
