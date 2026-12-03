package store

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/michaelyang12/spindle/internal/contract"
)

// TaggedSubject is one subject of tag ls (urn:spindle:tag.ls:2
// TaggedSubject). Type, ID and Name are for the text view.
type TaggedSubject struct {
	Subject        any                `json:"subject"`
	Tags           []contract.TagRef  `json:"tags"`
	Affinity       *contract.Affinity `json:"affinity"`
	LastJudgmentID int64              `json:"last_judgment_id"`

	Type string `json:"-"`
	ID   string `json:"-"`
	Name string `json:"-"`
}

// TagQuery selects subjects by their current tags. Tags are vocabulary
// names (see LookupTags). Tags are not inherited: an artist's tag does not
// apply to its tracks.
type TagQuery struct {
	// All must all be present; Any needs at least one; Not must be absent.
	All, Any, Not []string
	// Types limits subject types (empty for all).
	Types []string
	// MinRank and MaxRank, when set, require an energy tag in that rank range.
	MinRank, MaxRank *int
	// Sort is "recent" (latest tagging first, the default) or "affinity"
	// (tracks by affinity first).
	Sort string
}

// TagLsOrder is the declared order of tag ls for a --sort value.
func TagLsOrder(sort string) []string {
	if sort == "affinity" {
		return []string{"-affinity", "-last_judgment_id"}
	}
	return []string{"-last_judgment_id"}
}

// TaggedWith lists one page of the subjects matching tq (limit 0 for no
// cap), in TagLsOrder(tq.Sort). last_judgment_id is unique per subject: a
// judgment tags one subject.
func TaggedWith(ctx context.Context, q Querier, tq TagQuery, limit, offset int) (contract.List[TaggedSubject], error) {
	where, args := tagQueryWhere(tq)
	order := `s.last DESC`
	if tq.Sort == "affinity" {
		order = `a.score IS NULL, a.score DESC, s.last DESC`
	}
	base := `WITH ct AS MATERIALIZED (SELECT subject_type, subject_id, tag, kind, rank, judgment_id FROM current_tags),
		s AS (SELECT subject_type, subject_id, max(judgment_id) AS last FROM ct GROUP BY subject_type, subject_id)
		SELECT %s FROM s LEFT JOIN track_affinity a ON s.subject_type = 'track' AND a.track_id = s.subject_id
		CROSS JOIN affinity_weights w ` + where
	var total int
	if err := q.QueryRowContext(ctx, fmt.Sprintf(base, "count(*)"), args...).Scan(&total); err != nil {
		return contract.List[TaggedSubject]{}, err
	}
	sqlLimit := limit
	if sqlLimit <= 0 {
		sqlLimit = -1
	}
	rows, err := q.QueryContext(ctx, fmt.Sprintf(base, "s.subject_type, s.subject_id, s.last, a.track_id IS NOT NULL, "+affinitySQL)+
		` ORDER BY `+order+` LIMIT ? OFFSET ?`, append(args, sqlLimit, offset)...)
	if err != nil {
		return contract.List[TaggedSubject]{}, err
	}
	var items []TaggedSubject
	for rows.Next() {
		var s TaggedSubject
		var hasAffinity bool
		var parts [9]sql.NullFloat64
		dst := []any{&s.Type, &s.ID, &s.LastJudgmentID, &hasAffinity}
		for i := range parts {
			dst = append(dst, &parts[i])
		}
		if err := rows.Scan(dst...); err != nil {
			rows.Close()
			return contract.List[TaggedSubject]{}, err
		}
		if s.Type == "track" && hasAffinity {
			s.Affinity = affinityOf(parts)
		}
		items = append(items, s)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return contract.List[TaggedSubject]{}, err
	}
	for i := range items {
		if items[i], err = fillTagged(ctx, q, items[i]); err != nil {
			return contract.List[TaggedSubject]{}, err
		}
	}
	return contract.NewList(items, total, limit, offset, TagLsOrder(tq.Sort)), nil
}

// tagQueryWhere is the WHERE clause over subjects s (and their tags ct)
// that tq asks for.
func tagQueryWhere(tq TagQuery) (string, []any) {
	in := func(vals []string) (string, []any) {
		args := make([]any, len(vals))
		for i, v := range vals {
			args[i] = v
		}
		return strings.TrimSuffix(strings.Repeat("?,", len(vals)), ","), args
	}
	const has = `EXISTS (SELECT 1 FROM ct WHERE ct.subject_type = s.subject_type AND ct.subject_id = s.subject_id AND `
	var conds []string
	var args []any
	if len(tq.Types) > 0 {
		ph, a := in(tq.Types)
		conds, args = append(conds, `s.subject_type IN (`+ph+`)`), append(args, a...)
	}
	for _, t := range slices.Compact(slices.Sorted(slices.Values(tq.All))) {
		conds, args = append(conds, has+`ct.tag = ?)`), append(args, t)
	}
	if len(tq.Any) > 0 {
		ph, a := in(tq.Any)
		conds, args = append(conds, has+`ct.tag IN (`+ph+`))`), append(args, a...)
	}
	if len(tq.Not) > 0 {
		ph, a := in(tq.Not)
		conds, args = append(conds, `NOT `+has+`ct.tag IN (`+ph+`))`), append(args, a...)
	}
	if tq.MinRank != nil || tq.MaxRank != nil {
		lo, hi := -1<<31, 1<<31
		if tq.MinRank != nil {
			lo = *tq.MinRank
		}
		if tq.MaxRank != nil {
			hi = *tq.MaxRank
		}
		conds, args = append(conds, has+`ct.kind = 'energy' AND ct.rank BETWEEN ? AND ?)`), append(args, lo, hi)
	}
	if len(conds) == 0 {
		return "", args
	}
	return "WHERE " + strings.Join(conds, " AND "), args
}

// affinityOf builds an affinity from the columns of affinitySQL: the score,
// then the weighted components.
func affinityOf(parts [9]sql.NullFloat64) *contract.Affinity {
	v := func(i int) float64 { return math.Round(parts[i].Float64*1000) / 1000 }
	return &contract.Affinity{Score: v(0), Max: contract.AffinityMax, Components: contract.AffinityComponents{
		Saved: v(1), Playlists: v(2), SavedAlbum: v(3), FollowedArtist: v(4),
		TopShort: v(5), TopMedium: v(6), TopLong: v(7), Plays: v(8),
	}}
}

// fillTagged adds a listed subject's reference, display name and current
// tags.
func fillTagged(ctx context.Context, q Querier, s TaggedSubject) (TaggedSubject, error) {
	ref, err := SubjectRefOr(ctx, q, s.Type, s.ID)
	if err != nil {
		return s, err
	}
	name, err := subjectName(ctx, q, s.Type, s.ID)
	if err != nil {
		return s, err
	}
	entries, err := TagEntries(ctx, q, s.Type, s.ID)
	if err != nil {
		return s, err
	}
	tags := make([]contract.TagRef, len(entries))
	for i, e := range entries {
		tags[i] = contract.TagRef{Tag: e.Tag, Kind: e.Kind}
	}
	s.Subject, s.Name, s.Tags = ref, name, tags
	return s, nil
}
