package store

import (
	"context"
	"database/sql"
)

// Judgment is one row of the judgment history.
type Judgment struct {
	ID        int64   `json:"id" yaml:"id"`
	CreatedAt string  `json:"created_at" yaml:"created_at"`
	Subject   Subject `json:"subject" yaml:"subject"`
	Op        string  `json:"op" yaml:"op"`
	Tag       string  `json:"tag,omitempty" yaml:"tag,omitempty"`
	Note      string  `json:"note,omitempty" yaml:"note,omitempty"`
	Reason    string  `json:"reason,omitempty" yaml:"reason,omitempty"`
}

// ExportVersion is the format version of Export.
const ExportVersion = 1

// Export is the vocabulary (retired tags included) and the full judgment
// history.
type Export struct {
	Version    int        `json:"version" yaml:"version"`
	ExportedAt string     `json:"exported_at" yaml:"exported_at"`
	Vocab      []VocabTag `json:"vocab" yaml:"vocab"`
	Judgments  []Judgment `json:"judgments" yaml:"judgments"`
}

// BuildExport reads the vocabulary and history in one transaction, so the
// judgments only name tags the export lists.
func BuildExport(ctx context.Context, db *DB) (*Export, error) {
	out := &Export{Version: ExportVersion, ExportedAt: Now()}
	err := db.Tx(ctx, func(tx *sql.Tx) error {
		var err error
		if out.Vocab, err = ListVocab(ctx, tx, "", true); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT id, created_at, subject_type, subject_id, op, coalesce(tag, ''), coalesce(note, ''), coalesce(reason, '')
			FROM judgments ORDER BY id`)
		if err != nil {
			return err
		}
		defer rows.Close()
		out.Judgments = []Judgment{}
		for rows.Next() {
			var j Judgment
			if err := rows.Scan(&j.ID, &j.CreatedAt, &j.Subject.Type, &j.Subject.ID, &j.Op, &j.Tag, &j.Note, &j.Reason); err != nil {
				return err
			}
			out.Judgments = append(out.Judgments, j)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		rows.Close()
		names := map[string]string{}
		for i := range out.Judgments {
			s := &out.Judgments[i].Subject
			key := s.Type + ":" + s.ID
			name, ok := names[key]
			if !ok {
				if name, err = subjectName(ctx, tx, s.Type, s.ID); err != nil {
					return err
				}
				names[key] = name
			}
			s.Name = name
		}
		return nil
	})
	return out, err
}
