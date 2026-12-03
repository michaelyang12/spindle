package store

import (
	"context"
	"database/sql"
	"errors"
	"github.com/michaelyang12/spindle/internal/contract"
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
