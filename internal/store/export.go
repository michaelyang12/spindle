package store

import (
	"context"
	"database/sql"
	"github.com/michaelyang12/spindle/internal/contract"
)

// Judgment is one row of the judgment history, as export reports it.
// Subject is the closed reference (store.SubjectRefOr).
type Judgment struct {
	ID        int64   `json:"id"`
	CreatedAt string  `json:"created_at"`
	Subject   any     `json:"subject"`
	Op        string  `json:"op"`
	Tag       *string `json:"tag"`
	Text      *string `json:"text"`
	Reason    *string `json:"reason"`
	Cause     string  `json:"cause"`
	CauseRef  *string `json:"cause_ref"`
}

// Export is the vocabulary (retired tags included) and the full judgment
// history: the data of urn:spindle:export:2.
type Export struct {
	Vocab     contract.List[VocabTag] `json:"vocab"`
	Judgments contract.List[Judgment] `json:"judgments"`
}

// VocabOrder and JudgmentOrder are the export lists' orders.
var (
	VocabOrder    = []string{"kind", "rank", "name"}
	JudgmentOrder = []string{"id"}
)

// BuildExport reads the vocabulary and history in one transaction, so the
// judgments only name tags the export lists. Identical database state gives
// identical data.
func BuildExport(ctx context.Context, db *DB) (*Export, error) {
	var out Export
	err := db.Tx(ctx, func(tx *sql.Tx) error {
		vocab, err := ListVocab(ctx, tx, "", true)
		if err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT j.id, j.created_at, j.subject_type, j.subject_id, j.op, j.tag, j.note, j.reason,
				coalesce(c.cause, 'requested'), c.cause_ref
			FROM judgments j LEFT JOIN judgment_causes c ON c.judgment_id = j.id ORDER BY j.id`)
		if err != nil {
			return err
		}
		defer rows.Close()
		type row struct {
			j        Judgment
			typ, id  string
			tag, txt sql.NullString
			why, ref sql.NullString
		}
		var all []row
		for rows.Next() {
			var r row
			if err := rows.Scan(&r.j.ID, &r.j.CreatedAt, &r.typ, &r.id, &r.j.Op, &r.tag, &r.txt, &r.why, &r.j.Cause, &r.ref); err != nil {
				return err
			}
			all = append(all, r)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		rows.Close()
		refs := map[string]any{}
		judgments := make([]Judgment, len(all))
		for i, r := range all {
			key := r.typ + ":" + r.id
			ref, ok := refs[key]
			if !ok {
				if ref, err = SubjectRefOr(ctx, tx, r.typ, r.id); err != nil {
					return err
				}
				refs[key] = ref
			}
			j := r.j
			j.CreatedAt, j.Subject = contract.StoredTime(j.CreatedAt), ref
			j.Tag, j.Text, j.Reason, j.CauseRef = nullable(r.tag), nullable(r.txt), nullable(r.why), nullable(r.ref)
			judgments[i] = j
		}
		out = Export{Vocab: contract.Complete(vocab, VocabOrder), Judgments: contract.Complete(judgments, JudgmentOrder)}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func nullable(s sql.NullString) *string {
	if !s.Valid {
		return nil
	}
	return &s.String
}
