package store

import (
	"context"
	"database/sql"
	"fmt"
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

// TagChange is what a TagOp did to its subject.
type TagChange struct {
	Subject Subject  `json:"subject"`
	Added   []string `json:"added"`
	Removed []string `json:"removed"`
	// Unchanged tags were already in the requested state.
	Unchanged []string `json:"unchanged"`
	// Replaced are energy tags removed because another energy tag was added.
	Replaced []string `json:"replaced"`
}

// CheckTagOp rejects ops that cannot apply: no reason, more than one energy
// level to add, or a tag both added and removed.
func CheckTagOp(op TagOp) error {
	if strings.TrimSpace(op.Reason) == "" {
		return &InvalidError{Msg: "a reason is required: say why, so the judgment can be reviewed later"}
	}
	if len(op.Add) == 0 && len(op.Remove) == 0 {
		return &InvalidError{Msg: "no tags to add or remove"}
	}
	var energy []string
	for _, t := range op.Add {
		if t.Kind == "energy" {
			energy = append(energy, t.Name)
		}
		if slices.ContainsFunc(op.Remove, func(r ResolvedTag) bool { return r.Name == t.Name }) {
			return &InvalidError{Msg: fmt.Sprintf("%q is both added and removed", t.Name)}
		}
	}
	if len(energy) > 1 {
		return &InvalidError{Msg: fmt.Sprintf("a subject has one energy level; got %s", strings.Join(energy, " and "))}
	}
	return nil
}

// ApplyTagOps records the ops in one transaction, in order: for each,
// removals, then additions. Adding an energy tag removes the subject's other
// energy tag, since a subject sits at one point on the scale.
func ApplyTagOps(ctx context.Context, db *DB, ops []TagOp) ([]TagChange, error) {
	return RecordTagOps(ctx, db, func(Querier) ([]TagOp, error) { return ops, nil })
}

// RecordTagOps runs prepare inside the write transaction, then checks and
// records the ops it returns as ApplyTagOps does. Subjects and tags that
// prepare resolves through q are the ones written: a concurrent vocab
// rename or rm either commits first, and prepare sees it, or waits for this
// transaction. If prepare or a check fails, nothing is recorded and its
// error is returned as is.
func RecordTagOps(ctx context.Context, db *DB, prepare func(q Querier) ([]TagOp, error)) ([]TagChange, error) {
	var out []TagChange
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
		return nil, err
	}
	return out, nil
}

func recordTagOps(ctx context.Context, tx *sql.Tx, ops []TagOp) ([]TagChange, error) {
	out := make([]TagChange, 0, len(ops))
	now := Now()
	for _, op := range ops {
		s, reason := op.Subject, strings.TrimSpace(op.Reason)
		current, err := currentTagKinds(ctx, tx, s)
		if err != nil {
			return nil, err
		}
		ch := TagChange{Subject: s, Added: []string{}, Removed: []string{}, Unchanged: []string{}, Replaced: []string{}}
		for _, t := range op.Remove {
			if _, has := current[t.Name]; !has {
				ch.Unchanged = append(ch.Unchanged, t.Name)
				continue
			}
			if err := insertJudgment(ctx, tx, s, "remove", t.Name, reason, now); err != nil {
				return nil, err
			}
			delete(current, t.Name)
			ch.Removed = append(ch.Removed, t.Name)
		}
		for _, t := range op.Add {
			if _, has := current[t.Name]; has {
				ch.Unchanged = append(ch.Unchanged, t.Name)
				continue
			}
			if t.Kind == "energy" {
				for _, name := range sortedKeys(current) {
					if current[name] != "energy" {
						continue
					}
					if err := insertJudgment(ctx, tx, s, "remove", name, "replaced by "+t.Name+": "+reason, now); err != nil {
						return nil, err
					}
					delete(current, name)
					ch.Replaced = append(ch.Replaced, name)
				}
			}
			if err := insertJudgment(ctx, tx, s, "add", t.Name, reason, now); err != nil {
				return nil, err
			}
			current[t.Name] = t.Kind
			ch.Added = append(ch.Added, t.Name)
		}
		out = append(out, ch)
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
func ApplyTags(ctx context.Context, db *DB, subjects []Subject, tags []ResolvedTag, op, reason string) ([]TagChange, error) {
	ops, err := TagOpsFor(subjects, tags, op, reason)
	if err != nil {
		return nil, err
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
