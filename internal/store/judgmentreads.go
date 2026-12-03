package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"github.com/michaelyang12/spindle/internal/contract"
	"slices"
	"strings"
)

// NoteResult is what AddNotes did for one subject: recorded a note, or
// found the same text as the subject's latest note (already_noted) and
// recorded nothing. Note is the recorded or the existing note.
type NoteResult struct {
	Subject Subject
	Status  string
	Note    contract.NoteEntry
}

// AddNotes records the same note on every subject prepare resolves, in one
// transaction with the resolution. A subject whose latest note has the same
// text gets no new note (G8: replaying a batch records nothing). If prepare
// fails, nothing is recorded and its error is returned as is. recordedAt is
// the time on the notes recorded, or "" when none was.
func AddNotes(ctx context.Context, db *DB, text string, prepare func(q Querier) ([]Subject, error)) (recordedAt string, out []NoteResult, err error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return "", nil, &InvalidError{Msg: "the note is empty"}
	}
	err = db.Tx(ctx, func(tx *sql.Tx) error {
		subs, err := prepare(tx)
		if err != nil {
			return err
		}
		now := Now()
		results := make([]NoteResult, 0, len(subs))
		for _, s := range subs {
			var id int64
			var latest, at string
			err := tx.QueryRowContext(ctx, `SELECT id, note, created_at FROM judgments WHERE subject_type = ? AND subject_id = ? AND op = 'note' ORDER BY id DESC LIMIT 1`,
				s.Type, s.ID).Scan(&id, &latest, &at)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			if err == nil && latest == text {
				results = append(results, NoteResult{Subject: s, Status: "already_noted",
					Note: contract.NoteEntry{JudgmentID: id, Text: latest, CreatedAt: contract.StoredTime(at)}})
				continue
			}
			res, err := tx.ExecContext(ctx, `INSERT INTO judgments (subject_type, subject_id, op, note, created_at) VALUES (?, ?, 'note', ?, ?)`,
				s.Type, s.ID, text, now)
			if err != nil {
				return err
			}
			if id, err = res.LastInsertId(); err != nil {
				return err
			}
			recordedAt = now
			results = append(results, NoteResult{Subject: s, Status: "recorded",
				Note: contract.NoteEntry{JudgmentID: id, Text: text, CreatedAt: contract.StoredTime(now)}})
		}
		out = results
		return nil
	})
	if err != nil {
		return "", nil, err
	}
	return recordedAt, out, nil
}

type CurrentTag struct {
	Tag      string `json:"tag"`
	Kind     string `json:"kind"`
	TaggedAt string `json:"tagged_at"`
	Reason   string `json:"reason"`
}

type Note struct {
	Text      string `json:"text"`
	CreatedAt string `json:"created_at"`
}

// SubjectJudgments returns a subject's current tags (by kind, then name)
// and notes (newest first).
func SubjectJudgments(ctx context.Context, q Querier, typ, id string) ([]CurrentTag, []Note, error) {
	rows, err := q.QueryContext(ctx, `SELECT tag, kind, tagged_at, coalesce(reason, '') FROM current_tags
		WHERE subject_type = ? AND subject_id = ?
		ORDER BY CASE kind WHEN 'mood' THEN 0 WHEN 'energy' THEN 1 WHEN 'context' THEN 2 ELSE 3 END, tag`, typ, id)
	if err != nil {
		return nil, nil, err
	}
	tags := []CurrentTag{}
	for rows.Next() {
		var t CurrentTag
		if err := rows.Scan(&t.Tag, &t.Kind, &t.TaggedAt, &t.Reason); err != nil {
			rows.Close()
			return nil, nil, err
		}
		tags = append(tags, t)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	rows, err = q.QueryContext(ctx, `SELECT note, created_at FROM judgments WHERE subject_type = ? AND subject_id = ? AND op = 'note' ORDER BY id DESC`, typ, id)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	notes := []Note{}
	for rows.Next() {
		var n Note
		if err := rows.Scan(&n.Text, &n.CreatedAt); err != nil {
			return nil, nil, err
		}
		notes = append(notes, n)
	}
	return tags, notes, rows.Err()
}

type TaggedSubject struct {
	Subject
	URI  string   `json:"uri"`
	Tags []string `json:"tags"`
	// Affinity is a track's score (spindle schema track_affinity); null for
	// other types.
	Affinity *float64 `json:"affinity"`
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

// TaggedWith lists subjects matching q.
func TaggedWith(ctx context.Context, q Querier, tq TagQuery, limit int, hint string) (List[TaggedSubject], error) {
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
	where := ""
	if len(conds) > 0 {
		where = "WHERE " + strings.Join(conds, " AND ")
	}
	order := `s.last DESC`
	if tq.Sort == "affinity" {
		order = `af.score IS NULL, af.score DESC, s.last DESC`
	}
	base := `WITH ct AS MATERIALIZED (SELECT subject_type, subject_id, tag, kind, rank, judgment_id FROM current_tags),
		s AS (SELECT subject_type, subject_id, max(judgment_id) AS last FROM ct GROUP BY subject_type, subject_id)
		SELECT %s FROM s LEFT JOIN track_affinity af ON s.subject_type = 'track' AND af.track_id = s.subject_id ` + where
	var total int
	if err := q.QueryRowContext(ctx, fmt.Sprintf(base, "count(*)"), args...).Scan(&total); err != nil {
		return List[TaggedSubject]{}, err
	}
	if limit <= 0 {
		limit = -1
	}
	rows, err := q.QueryContext(ctx, fmt.Sprintf(base, "s.subject_type, s.subject_id, af.score")+` ORDER BY `+order+` LIMIT ?`, append(args, limit)...)
	if err != nil {
		return List[TaggedSubject]{}, err
	}
	var items []TaggedSubject
	for rows.Next() {
		var s TaggedSubject
		var score sql.NullFloat64
		if err := rows.Scan(&s.Type, &s.ID, &score); err != nil {
			rows.Close()
			return List[TaggedSubject]{}, err
		}
		if s.Type == "track" {
			s.Affinity = &score.Float64
		}
		items = append(items, s)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return List[TaggedSubject]{}, err
	}
	for i := range items {
		s := &items[i]
		s.URI = s.Subject.URI()
		if s.Name, err = subjectName(ctx, q, s.Type, s.ID); err != nil {
			return List[TaggedSubject]{}, err
		}
		current, _, err := SubjectJudgments(ctx, q, s.Type, s.ID)
		if err != nil {
			return List[TaggedSubject]{}, err
		}
		s.Tags = []string{}
		for _, t := range current {
			s.Tags = append(s.Tags, t.Tag)
		}
	}
	return NewList(items, total, hint), nil
}
