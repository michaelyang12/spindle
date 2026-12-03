package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/michaelyang12/spindle/internal/contract"
	"slices"
	"strconv"
	"strings"
)

const kindOrder = `CASE v.kind WHEN 'mood' THEN 0 WHEN 'energy' THEN 1 WHEN 'context' THEN 2 ELSE 3 END`

// ListVocab returns the vocabulary by kind (TagKinds order), then energy
// rank, then name. kind "" lists every kind; retired includes renamed and
// dropped tags. Replaces lists the old names of tags renamed into each.
func ListVocab(ctx context.Context, q Querier, kind string, retired bool) ([]VocabTag, error) {
	return readVocab(ctx, q, `(?1 = '' OR v.kind = ?1) AND (?2 OR v.retired_at IS NULL)`, kind, retired)
}

// getVocab reads the stored row of one tag, retired or not.
func getVocab(ctx context.Context, q Querier, name string) (VocabTag, error) {
	tags, err := readVocab(ctx, q, `v.name = ?1`, name)
	if err != nil {
		return VocabTag{}, err
	}
	if len(tags) != 1 {
		return VocabTag{}, fmt.Errorf("vocab: tag %q is not stored", name)
	}
	return tags[0], nil
}

// readVocab returns the tags matching where (over tag_vocab v) in ListVocab
// order.
func readVocab(ctx context.Context, q Querier, where string, args ...any) ([]VocabTag, error) {
	rows, err := q.QueryContext(ctx, `WITH uses AS (SELECT tag, count(*) AS n FROM current_tags GROUP BY tag)
		SELECT v.name, v.kind, v.rank, v.description,
			(SELECT json_group_array(alias) FROM (SELECT alias FROM tag_alias a WHERE a.tag = v.name ORDER BY alias)),
			(SELECT json_group_array(name) FROM (SELECT r.name FROM tag_vocab r WHERE r.replaced_by = v.name ORDER BY r.name)),
			coalesce(u.n, 0), coalesce(v.retired_at, ''), v.replaced_by
		FROM tag_vocab v LEFT JOIN uses u ON u.tag = v.name
		WHERE `+where+`
		ORDER BY `+kindOrder+`, v.rank, v.name`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []VocabTag{}
	for rows.Next() {
		var v VocabTag
		var rank sql.NullInt64
		var aliases, replaces, retired string
		var desc sql.NullString
		if err := rows.Scan(&v.Name, &v.Kind, &rank, &desc, &aliases, &replaces, &v.UseCount, &retired, &v.ReplacedBy); err != nil {
			return nil, err
		}
		if desc.Valid {
			v.Description = &desc.String
		}
		v.RetiredAt = contract.StoredTimeOrNull(retired)
		if rank.Valid {
			r := int(rank.Int64)
			v.Rank = &r
		}
		if err := json.Unmarshal([]byte(aliases), &v.Aliases); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(replaces), &v.Replaces); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// AddVocab adds a tag. Energy tags need a rank not used by another energy
// tag; other kinds take none. A retired tag of the same kind is revived.
func AddVocab(ctx context.Context, db *DB, name, kind string, rank *int, description string) (VocabChange, error) {
	name = NormalizeTag(name)
	if err := checkTagName("tag", name); err != nil {
		return VocabChange{}, err
	}
	switch {
	case !slices.Contains(TagKinds, kind):
		return VocabChange{}, &InvalidError{Msg: fmt.Sprintf("--kind must be one of %s", strings.Join(TagKinds, ", "))}
	case kind == "energy" && rank == nil:
		return VocabChange{}, &InvalidError{Msg: "energy tags need --rank to place them on the scale (low 10, mid 20, high 30, peak 40)"}
	case kind != "energy" && rank != nil:
		return VocabChange{}, &InvalidError{Msg: "--rank only applies to energy tags"}
	}
	ch := VocabChange{Action: "added", Affected: []Affected{}}
	err := db.Tx(ctx, func(tx *sql.Tx) error {
		use, oldKind, err := nameUse(ctx, tx, name)
		if err != nil {
			return err
		}
		if use == "retired" && oldKind != kind {
			return &VocabError{Msg: fmt.Sprintf("%q was a %s tag (retired); a retired name keeps its kind", name, oldKind), Fix: "spindle vocab ls --retired"}
		}
		if use != "" && use != "retired" {
			return nameTaken(name, use, oldKind)
		}
		if err := rankFree(ctx, tx, rank); err != nil {
			return err
		}
		if use == "retired" {
			ch.Action = "revived"
			_, err = tx.ExecContext(ctx, `UPDATE tag_vocab SET retired_at = NULL, replaced_by = NULL, rank = ?, description = coalesce(?, description) WHERE name = ?`,
				rank, nullString(description), name)
		} else {
			_, err = tx.ExecContext(ctx, `INSERT INTO tag_vocab (name, kind, rank, description, created_at) VALUES (?, ?, ?, ?, ?)`,
				name, kind, rank, nullString(description), Now())
		}
		if err != nil {
			return err
		}
		// Return what was stored: a revived tag keeps its old description
		// unless a new one is given, and may carry aliases and uses.
		stored, err := getVocab(ctx, tx, name)
		ch.Tag = &stored
		return err
	})
	if err != nil {
		return VocabChange{}, err
	}
	return ch, nil
}

func rankFree(ctx context.Context, q Querier, rank *int) error {
	if rank == nil {
		return nil
	}
	taken, err := lookupString(ctx, q, `SELECT name FROM tag_vocab WHERE kind = 'energy' AND rank = ? AND retired_at IS NULL`, *rank)
	if err != nil {
		return err
	}
	if taken != "" {
		return &VocabError{Msg: fmt.Sprintf("energy rank %d is taken by %q", *rank, taken), Fix: "spindle vocab ls --kind energy"}
	}
	return nil
}

// nameUse says what name is in the vocabulary: "" (free), "tag", "retired",
// "alias" or "legacy" (an older spelling with "-" or "_" reads the same);
// what is the tag's kind, the tag an alias resolves to, or the older name.
func nameUse(ctx context.Context, q Querier, name string) (use, what string, err error) {
	var kind, retired string
	err = q.QueryRowContext(ctx, `SELECT kind, coalesce(retired_at, '') FROM tag_vocab WHERE name = ?`, name).Scan(&kind, &retired)
	switch {
	case err == nil && retired != "":
		return "retired", kind, nil
	case err == nil:
		return "tag", kind, nil
	case !errors.Is(err, sql.ErrNoRows):
		return "", "", err
	}
	of, err := lookupString(ctx, q, `SELECT tag FROM tag_alias WHERE alias = ?`, name)
	if err != nil || of != "" {
		return "alias", of, err
	}
	// A name stored before "-" and "_" read as spaces would be shadowed.
	legacy, err := lookupString(ctx, q, `SELECT name FROM tag_vocab WHERE name <> ?1 AND replace(replace(name, '-', ' '), '_', ' ') = ?1
		UNION ALL SELECT alias FROM tag_alias WHERE alias <> ?1 AND replace(replace(alias, '-', ' '), '_', ' ') = ?1 LIMIT 1`, name)
	if err != nil || legacy == "" {
		return "", "", err
	}
	return "legacy", legacy, nil
}

func nameTaken(name, use, what string) error {
	switch use {
	case "legacy":
		return &VocabError{Msg: fmt.Sprintf("%q is how the older name %q reads now; rename that one instead", name, what),
			Fix: "spindle vocab rename " + ShellQuote(what) + " " + ShellQuote(name) + " --reason 'new spelling'"}
	case "alias":
		return &VocabError{Msg: fmt.Sprintf("%q is already an alias of %q", name, what), Fix: "spindle vocab unalias " + ShellQuote(name)}
	case "retired":
		return &VocabError{Msg: fmt.Sprintf("%q is a retired %s tag", name, what), Fix: "spindle vocab add " + ShellQuote(name) + " --kind " + what}
	}
	return &VocabError{Msg: fmt.Sprintf("%q is already a %s tag", name, what), Fix: "spindle vocab ls"}
}

// AddAlias makes alias resolve to tag (itself a tag, an alias or a renamed
// tag, which are followed to the current tag). It returns the tag.
func AddAlias(ctx context.Context, db *DB, alias, tag string) (VocabChange, error) {
	alias, tag = NormalizeTag(alias), NormalizeTag(tag)
	if err := checkTagName("alias", alias); err != nil {
		return VocabChange{}, err
	}
	if strings.TrimSpace(tag) == "" {
		return VocabChange{}, &InvalidError{Msg: "tag is empty"}
	}
	ch := VocabChange{Action: "alias_added", Alias: alias, Affected: []Affected{}}
	err := db.Tx(ctx, func(tx *sql.Tx) error {
		if use, what, err := nameUse(ctx, tx, alias); err != nil {
			return err
		} else if use != "" {
			return nameTaken(alias, use, what)
		}
		given := tag
		tag, err := storedName(ctx, tx, tag)
		if err != nil {
			return err
		}
		r, ok, err := resolveTag(ctx, tx, tag)
		if err != nil {
			return err
		}
		if !ok {
			msg := fmt.Sprintf("there is no tag %q to alias to", tag)
			if sug, err := suggest(ctx, tx, tag); err != nil {
				return err
			} else if len(sug) > 0 {
				msg += "; did you mean " + strings.Join(sug, ", ") + "?"
			}
			return &VocabError{Msg: msg, Fix: "spindle vocab ls", Unknown: true}
		}
		if ch.Match, err = VocabMatch(ctx, tx, given, r.Name, r.MatchType); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO tag_alias (alias, tag, created_at) VALUES (?, ?, ?)`, alias, r.Name, Now()); err != nil {
			return err
		}
		v, err := getVocab(ctx, tx, r.Name)
		ch.Tag = &v
		return err
	})
	if err != nil {
		return VocabChange{}, err
	}
	return ch, nil
}

// RemoveAlias deletes an alias; judgments never store aliases, so nothing
// else changes.
func RemoveAlias(ctx context.Context, db *DB, alias string) (VocabChange, error) {
	ch := VocabChange{Action: "alias_removed", Affected: []Affected{}}
	given := alias
	err := db.Tx(ctx, func(tx *sql.Tx) error {
		raw := strings.Join(strings.Fields(strings.ToLower(alias)), " ")
		if exact, err := lookupString(ctx, tx, `SELECT alias FROM tag_alias WHERE alias = ?`, raw); err != nil {
			return err
		} else if exact == "" {
			if alias, err = storedName(ctx, tx, alias); err != nil {
				return err
			}
		} else {
			alias = exact
		}
		tag, err := lookupString(ctx, tx, `SELECT tag FROM tag_alias WHERE alias = ?`, alias)
		if err != nil {
			return err
		}
		if tag == "" {
			var into, kind string
			var rank sql.NullInt64
			err := tx.QueryRowContext(ctx, `SELECT coalesce(replaced_by, ''), kind, rank FROM tag_vocab WHERE name = ?`, alias).Scan(&into, &kind, &rank)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			if into != "" {
				fix := "spindle vocab add " + ShellQuote(alias) + " --kind " + kind
				if rank.Valid {
					taken, err := lookupString(ctx, tx, `SELECT name FROM tag_vocab WHERE kind = 'energy' AND rank = ? AND retired_at IS NULL`, rank.Int64)
					if err != nil {
						return err
					}
					if taken == "" {
						fix += " --rank " + strconv.FormatInt(rank.Int64, 10)
					} else {
						fix += " --rank <a free rank>"
					}
				}
				return &VocabError{Msg: fmt.Sprintf("%q is not an alias but a tag renamed to %q, kept for its judgments; reviving it frees it from %q", alias, into, into), Fix: fix}
			}
			return &VocabError{Msg: fmt.Sprintf("%q is not an alias", alias), Fix: "spindle vocab ls", Unknown: true}
		}
		ch.Alias = alias
		if ch.Match, err = VocabMatch(ctx, tx, given, tag, "alias"); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `DELETE FROM tag_alias WHERE alias = ?`, alias); err != nil {
			return err
		}
		v, err := getVocab(ctx, tx, tag)
		ch.Tag = &v
		return err
	})
	if err != nil {
		return VocabChange{}, err
	}
	return ch, nil
}

// VocabChange is what renaming or dropping a tag did.
type VocabChange struct {
	// Action is added, revived, alias_added, alias_removed, renamed,
	// merged (into an existing tag), swapped (renamed to one of its own
	// aliases), deleted (never used) or retired (used, so kept in the
	// history).
	Action string
	// Tag is the tag as stored after the change; nil for deleted.
	Tag *VocabTag
	// OldName is the renamed or dropped tag's name. OldNameState says what
	// it is now, after a rename: "alias" (it was never used, so it became
	// an alias of the new tag) or "retired" (kept for its judgments,
	// resolving to the new tag).
	OldName      string
	OldNameState string
	// Alias is the alias added or removed.
	Alias string
	// Match is the lookup of the existing tag the command acted on.
	Match *contract.MatchResult
	// RecordedAt is the time on the generated judgments ("" for none).
	RecordedAt string
	// Affected are the subjects re-tagged or untagged, each with the
	// judgments generated for it.
	Affected []Affected
}

// Affected is one subject a vocabulary change re-tagged or untagged.
type Affected struct {
	Subject   Subject
	Judgments []contract.JudgmentRecord
}

// JudgmentCount is the number of judgments the change generated.
func (c VocabChange) JudgmentCount() int {
	n := 0
	for _, a := range c.Affected {
		n += len(a.Judgments)
	}
	return n
}

func liveTag(ctx context.Context, q Querier, name string) (kind string, rank sql.NullInt64, desc sql.NullString, err error) {
	err = q.QueryRowContext(ctx, `SELECT kind, rank, description FROM tag_vocab WHERE name = ? AND retired_at IS NULL`, name).Scan(&kind, &rank, &desc)
	if errors.Is(err, sql.ErrNoRows) {
		of, aerr := lookupString(ctx, q, `SELECT tag FROM tag_alias WHERE alias = ?`, name)
		if aerr != nil {
			return "", rank, desc, aerr
		}
		if of != "" {
			return "", rank, desc, &VocabError{Msg: fmt.Sprintf("%q is an alias of %q, not a tag", name, of), Fix: "spindle vocab rename " + ShellQuote(of) + " " + ShellQuote(name) + " --reason <why>"}
		}
		return "", rank, desc, &VocabError{Msg: fmt.Sprintf("%q is not a tag in the vocabulary", name), Fix: "spindle vocab ls", Unknown: true}
	}
	return kind, rank, desc, err
}

func taggedSubjects(ctx context.Context, q Querier, tag string) ([]Subject, error) {
	rows, err := q.QueryContext(ctx, `SELECT subject_type, subject_id FROM current_tags WHERE tag = ? ORDER BY judgment_id`, tag)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Subject
	for rows.Next() {
		var s Subject
		if err := rows.Scan(&s.Type, &s.ID); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func insertJudgment(ctx context.Context, tx *sql.Tx, s Subject, op, tag, reason, at, cause, causeRef string) (contract.JudgmentRecord, error) {
	res, err := tx.ExecContext(ctx, `INSERT INTO judgments (subject_type, subject_id, op, tag, reason, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		s.Type, s.ID, op, tag, nullString(reason), at)
	if err != nil {
		return contract.JudgmentRecord{}, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return contract.JudgmentRecord{}, err
	}
	rec := contract.JudgmentRecord{ID: id, Op: op, Tag: &tag, Cause: contract.CauseRequested}
	if cause == "" || cause == contract.CauseRequested {
		return rec, nil
	}
	rec.Cause = cause
	if causeRef != "" {
		rec.CauseRef = &causeRef
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO judgment_causes (judgment_id, cause, cause_ref) VALUES (?, ?, ?)`, id, cause, nullString(causeRef))
	return rec, err
}

// RenameTag renames tag old to new, or merges it into new when new is a
// tag of the same kind. Renaming to one of old's aliases swaps them; a
// retired tag of the same kind is revived. Subjects carrying old get a
// remove of old and an add of new (judgments, with reason), and old's
// aliases move to new. A used old tag is retired and resolves to new; an
// unused one becomes an alias of new (vocab unalias frees the name).
func RenameTag(ctx context.Context, db *DB, old, new, reason string) (VocabChange, error) {
	new = NormalizeTag(new)
	if err := checkTagName("tag", new); err != nil {
		return VocabChange{}, err
	}
	if strings.TrimSpace(reason) == "" {
		return VocabChange{}, &InvalidError{Msg: "--reason is required"}
	}
	ch := VocabChange{Action: "renamed", Affected: []Affected{}}
	reason = strings.TrimSpace(reason)
	err := db.Tx(ctx, func(tx *sql.Tx) error {
		given := old
		old, err := storedName(ctx, tx, old)
		if err != nil {
			return err
		}
		ch.OldName = old
		if old == new {
			return &InvalidError{Msg: "the new name is the same as the old one"}
		}
		kind, rank, desc, err := liveTag(ctx, tx, old)
		if err != nil {
			return err
		}
		use, what, err := nameUse(ctx, tx, new)
		if err != nil {
			return err
		}
		switch {
		case use == "legacy" && what == old:
			use = ""
		case use == "legacy":
			return nameTaken(new, use, what)
		case use == "alias" && what == old:
			if _, err := tx.ExecContext(ctx, `DELETE FROM tag_alias WHERE alias = ?`, new); err != nil {
				return err
			}
			use, ch.Action = "", "swapped"
		case use == "alias":
			return nameTaken(new, use, what)
		case (use == "tag" || use == "retired") && what != kind:
			return &VocabError{Msg: fmt.Sprintf("%q is a %s tag and %q a %s tag; only tags of one kind merge", old, kind, new, what), Fix: "spindle vocab ls"}
		case use == "tag":
			ch.Action = "merged"
		}
		if ch.Match, err = VocabMatch(ctx, tx, given, old, "exact"); err != nil {
			return err
		}
		used, err := lookupString(ctx, tx, `SELECT 1 FROM judgments WHERE tag = ? LIMIT 1`, old)
		if err != nil {
			return err
		}
		now := Now()
		// Retiring old first frees its energy rank for new.
		if _, err := tx.ExecContext(ctx, `UPDATE tag_vocab SET retired_at = ? WHERE name = ?`, now, old); err != nil {
			return err
		}
		switch use {
		case "retired":
			_, err = tx.ExecContext(ctx, `UPDATE tag_vocab SET retired_at = NULL, replaced_by = NULL, rank = ?, description = coalesce(description, ?) WHERE name = ?`, rank, desc, new)
		case "":
			_, err = tx.ExecContext(ctx, `INSERT INTO tag_vocab (name, kind, rank, description, created_at) VALUES (?, ?, ?, ?, ?)`, new, kind, rank, desc, now)
		}
		if err != nil {
			return err
		}
		for _, stmt := range []string{
			`UPDATE tag_vocab SET replaced_by = ?1 WHERE replaced_by = ?2`,
			`UPDATE tag_alias SET tag = ?1 WHERE tag = ?2`,
		} {
			if _, err := tx.ExecContext(ctx, stmt, new, old); err != nil {
				return err
			}
		}
		subs, err := taggedSubjects(ctx, tx, old)
		if err != nil {
			return err
		}
		cause := contract.CauseVocabRenamed
		if ch.Action == "merged" {
			cause = contract.CauseVocabMerged
		}
		for _, s := range subs {
			current, err := currentTagKinds(ctx, tx, s)
			if err != nil {
				return err
			}
			aff := Affected{Subject: s}
			rec, err := insertJudgment(ctx, tx, s, "remove", old, reason, now, cause, new)
			if err != nil {
				return err
			}
			aff.Judgments = append(aff.Judgments, rec)
			if _, has := current[new]; !has {
				rec, err := insertJudgment(ctx, tx, s, "add", new, reason, now, cause, old)
				if err != nil {
					return err
				}
				aff.Judgments = append(aff.Judgments, rec)
			}
			ch.Affected = append(ch.Affected, aff)
			ch.RecordedAt = now
		}
		if used != "" {
			ch.OldNameState = "retired"
			if _, err := tx.ExecContext(ctx, `UPDATE tag_vocab SET replaced_by = ? WHERE name = ?`, new, old); err != nil {
				return err
			}
		} else {
			ch.OldNameState = "alias"
			if _, err := tx.ExecContext(ctx, `DELETE FROM tag_vocab WHERE name = ?`, old); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO tag_alias (alias, tag, created_at) VALUES (?, ?, ?)`, old, new, now); err != nil {
				return err
			}
		}
		if err := nameSubjects(ctx, tx, ch.Affected); err != nil {
			return err
		}
		tag, err := getVocab(ctx, tx, new)
		ch.Tag = &tag
		return err
	})
	return ch, err
}

// RetireTag drops a tag from the vocabulary. A tag never used in a judgment
// is deleted with its aliases; a used one is removed from every subject
// carrying it (judgments, with reason) and kept, retired, for the history.
func RetireTag(ctx context.Context, db *DB, tag, reason string) (VocabChange, error) {
	if strings.TrimSpace(reason) == "" {
		return VocabChange{}, &InvalidError{Msg: "--reason is required"}
	}
	ch := VocabChange{Action: "deleted", Affected: []Affected{}}
	reason = strings.TrimSpace(reason)
	err := db.Tx(ctx, func(tx *sql.Tx) error {
		given := tag
		tag, err := storedName(ctx, tx, tag)
		if err != nil {
			return err
		}
		ch.OldName = tag
		if _, _, _, err := liveTag(ctx, tx, tag); err != nil {
			return err
		}
		if ch.Match, err = VocabMatch(ctx, tx, given, tag, "exact"); err != nil {
			return err
		}
		used, err := lookupString(ctx, tx, `SELECT 1 FROM judgments WHERE tag = ? LIMIT 1`, tag)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM tag_alias WHERE tag = ?`, tag); err != nil {
			return err
		}
		// Old names renamed into the tag stay retired, now without a
		// replacement (vocab add revives any of them).
		if _, err := tx.ExecContext(ctx, `UPDATE tag_vocab SET replaced_by = NULL WHERE replaced_by = ?`, tag); err != nil {
			return err
		}
		if used == "" {
			_, err := tx.ExecContext(ctx, `DELETE FROM tag_vocab WHERE name = ?`, tag)
			return err
		}
		ch.Action = "retired"
		subs, err := taggedSubjects(ctx, tx, tag)
		if err != nil {
			return err
		}
		now := Now()
		for _, s := range subs {
			rec, err := insertJudgment(ctx, tx, s, "remove", tag, reason, now, contract.CauseVocabRetired, "")
			if err != nil {
				return err
			}
			ch.Affected = append(ch.Affected, Affected{Subject: s, Judgments: []contract.JudgmentRecord{rec}})
			ch.RecordedAt = now
		}
		if _, err := tx.ExecContext(ctx, `UPDATE tag_vocab SET retired_at = ? WHERE name = ?`, now, tag); err != nil {
			return err
		}
		if err := nameSubjects(ctx, tx, ch.Affected); err != nil {
			return err
		}
		v, err := getVocab(ctx, tx, tag)
		ch.Tag = &v
		return err
	})
	return ch, err
}

// nameSubjects fills in the names of affected subjects.
func nameSubjects(ctx context.Context, q Querier, affected []Affected) error {
	for i := range affected {
		s := &affected[i].Subject
		name, err := subjectName(ctx, q, s.Type, s.ID)
		if err != nil {
			return err
		}
		s.Name = name
	}
	return nil
}
