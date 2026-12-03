package store

import (
	"context"
	"database/sql"
	"fmt"
	"github.com/michaelyang12/spindle/internal/contract"
	"slices"
	"strings"
)

// TagOp is a set of tags to remove from and add to one subject, with the
// reason stored on each judgment.
type TagOp struct {
	Subject Subject
	Add     []ResolvedTag
	Remove  []ResolvedTag
	Reason  string
}

// TagWrite is what one RecordTagOps recorded: the time stored on every
// judgment (empty when none was recorded), and one TagChange per op.
type TagWrite struct {
	RecordedAt string
	Changes    []TagChange
}

// TagChange is what a TagOp did to its subject.
type TagChange struct {
	Subject Subject
	// Tags has one result per requested tag: the op's Add, then its
	// Remove, each in order.
	Tags []TagResult
	// Judgments are every judgment recorded for the subject, generated
	// ones (energy_replaced) included, by ID.
	Judgments []contract.JudgmentRecord
}

// TagResult is one requested tag change. Status is recorded,
// already_tagged (an add the subject already carried) or not_tagged (a
// remove it did not carry); JudgmentID is set when recorded.
type TagResult struct {
	Op         string
	Index      int // in the op's Add or Remove
	Tag        ResolvedTag
	Status     string
	JudgmentID *int64
}

// Recorded reports whether any judgment was recorded for the subject.
func (c TagChange) Recorded() bool { return len(c.Judgments) > 0 }

// CheckTagOp rejects ops that cannot apply: no reason, nothing to change,
// more than one energy level to add, or a tag both added and removed.
func CheckTagOp(op TagOp) error {
	if strings.TrimSpace(op.Reason) == "" {
		return &InvalidError{Code: contract.ReasonRequired, Msg: "a reason is required: say why, so the judgment can be reviewed later"}
	}
	if len(op.Add) == 0 && len(op.Remove) == 0 {
		return &InvalidError{Code: contract.NoChanges, Msg: "no tags to add or remove"}
	}
	var energy []string
	for _, t := range op.Add {
		if t.Kind == "energy" {
			energy = append(energy, t.Name)
		}
		if slices.ContainsFunc(op.Remove, func(r ResolvedTag) bool { return r.Name == t.Name }) {
			return &InvalidError{Code: contract.AddRemoveOverlap, Msg: fmt.Sprintf("%q is both added and removed", t.Name)}
		}
	}
	if len(energy) > 1 {
		return &InvalidError{Code: contract.MultipleEnergy, Msg: fmt.Sprintf("a subject has one energy level; got %s", strings.Join(energy, " and "))}
	}
	return nil
}

// ApplyTagOps records the ops in one transaction, in order: for each,
// removals, then additions. Adding an energy tag removes the subject's other
// energy tag, since a subject sits at one point on the scale; that removal
// is recorded with cause energy_replaced.
func ApplyTagOps(ctx context.Context, db *DB, ops []TagOp) (TagWrite, error) {
	return RecordTagOps(ctx, db, func(Querier) ([]TagOp, error) { return ops, nil })
}

// RecordTagOps runs prepare inside the write transaction, then checks and
// records the ops it returns as ApplyTagOps does. Subjects and tags that
// prepare resolves through q are the ones written: a concurrent vocab
// rename or rm either commits first, and prepare sees it, or waits for this
// transaction. If prepare or a check fails, nothing is recorded and its
// error is returned as is.
func RecordTagOps(ctx context.Context, db *DB, prepare func(q Querier) ([]TagOp, error)) (TagWrite, error) {
	var out TagWrite
	err := db.Tx(ctx, func(tx *sql.Tx) error {
		ops, err := prepare(tx)
		if err != nil {
			return err
		}
		for _, op := range ops {
			if err := CheckTagOp(op); err != nil {
				return err
			}
		}
		out, err = recordTagOps(ctx, tx, ops)
		return err
	})
	if err != nil {
		return TagWrite{}, err
	}
	return out, nil
}

func recordTagOps(ctx context.Context, tx *sql.Tx, ops []TagOp) (TagWrite, error) {
	out := TagWrite{Changes: make([]TagChange, 0, len(ops))}
	now := Now()
	for _, op := range ops {
		s, reason := op.Subject, strings.TrimSpace(op.Reason)
		current, err := currentTagKinds(ctx, tx, s)
		if err != nil {
			return TagWrite{}, err
		}
		ch := TagChange{Subject: s, Judgments: []contract.JudgmentRecord{}}
		removed := make([]TagResult, 0, len(op.Remove))
		record := func(op, tag, cause, ref string) (*int64, error) {
			rec, err := insertJudgment(ctx, tx, s, op, tag, reason, now, cause, ref)
			if err != nil {
				return nil, err
			}
			ch.Judgments = append(ch.Judgments, rec)
			return &rec.ID, nil
		}
		for i, t := range op.Remove {
			r := TagResult{Op: "remove", Index: i, Tag: t, Status: "not_tagged"}
			if _, has := current[t.Name]; has {
				if r.JudgmentID, err = record("remove", t.Name, "", ""); err != nil {
					return TagWrite{}, err
				}
				r.Status = "recorded"
				delete(current, t.Name)
			}
			removed = append(removed, r)
		}
		for i, t := range op.Add {
			r := TagResult{Op: "add", Index: i, Tag: t, Status: "already_tagged"}
			if _, has := current[t.Name]; !has {
				if t.Kind == "energy" {
					for _, name := range sortedKeys(current) {
						if current[name] != "energy" {
							continue
						}
						if _, err := record("remove", name, contract.CauseEnergyReplaced, t.Name); err != nil {
							return TagWrite{}, err
						}
						delete(current, name)
					}
				}
				if r.JudgmentID, err = record("add", t.Name, "", ""); err != nil {
					return TagWrite{}, err
				}
				r.Status = "recorded"
				current[t.Name] = t.Kind
			}
			ch.Tags = append(ch.Tags, r)
		}
		ch.Tags = append(ch.Tags, removed...)
		if ch.Recorded() {
			out.RecordedAt = now
		}
		out.Changes = append(out.Changes, ch)
	}
	return out, nil
}

// TagOpsFor builds one op per subject that adds (op "add") or removes (op
// "remove") the same tags.
func TagOpsFor(subjects []Subject, tags []ResolvedTag, op, reason string) ([]TagOp, error) {
	ops := make([]TagOp, len(subjects))
	for i, s := range subjects {
		ops[i] = TagOp{Subject: s, Reason: reason}
		switch op {
		case "add":
			ops[i].Add = tags
		case "remove":
			ops[i].Remove = tags
		default:
			return nil, fmt.Errorf("unknown op %q", op)
		}
	}
	return ops, nil
}

// ApplyTags adds (op "add") or removes (op "remove") the same tags on each
// subject; see ApplyTagOps.
func ApplyTags(ctx context.Context, db *DB, subjects []Subject, tags []ResolvedTag, op, reason string) (TagWrite, error) {
	ops, err := TagOpsFor(subjects, tags, op, reason)
	if err != nil {
		return TagWrite{}, err
	}
	return ApplyTagOps(ctx, db, ops)
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func currentTagKinds(ctx context.Context, q Querier, s Subject) (map[string]string, error) {
	rows, err := q.QueryContext(ctx, `SELECT tag, kind FROM current_tags WHERE subject_type = ? AND subject_id = ?`, s.Type, s.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var tag, kind string
		if err := rows.Scan(&tag, &kind); err != nil {
			return nil, err
		}
		out[tag] = kind
	}
	return out, rows.Err()
}
