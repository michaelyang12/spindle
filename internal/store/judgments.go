package store

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/michaelyang12/spindle/internal/contract"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// TagKinds are the vocabulary kinds, in display order.
var TagKinds = []string{"mood", "energy", "context", "genre"}

// SubjectTypes are what judgments can be about.
var SubjectTypes = []string{"track", "artist", "album", "playlist"}

type VocabTag struct {
	Name string `json:"name" yaml:"name"`
	Kind string `json:"kind" yaml:"kind"`
	// Rank orders the energy scale; null for other kinds.
	Rank        *int     `json:"rank" yaml:"rank,omitempty"`
	Description string   `json:"description" yaml:"description,omitempty"`
	Aliases     []string `json:"aliases" yaml:"aliases,omitempty"`
	// Replaces lists renamed tags that now resolve to this one.
	Replaces []string `json:"replaces" yaml:"replaces,omitempty"`
	// Uses counts subjects that currently carry the tag.
	Uses int `json:"uses" yaml:"-"`
	// RetiredAt and ReplacedBy are set on renamed or dropped tags, which only
	// export lists.
	RetiredAt  string `json:"retired_at,omitempty" yaml:"retired_at,omitempty"`
	ReplacedBy string `json:"replaced_by,omitempty" yaml:"replaced_by,omitempty"`
}

// InvalidError is a malformed argument (an empty note, a tag name with
// punctuation): the invocation is at fault, not the vocabulary.
type InvalidError struct{ Msg string }

func (e *InvalidError) Error() string { return e.Msg }

// VocabError is a vocabulary change that conflicts with the vocabulary as it
// is; Fix is the command that resolves it, when there is one.
type VocabError struct {
	Msg string
	Fix string
	// Unknown is set when the name is not in the vocabulary at all.
	Unknown bool
}

func (e *VocabError) Error() string { return e.Msg }

// NormalizeTag lower-cases a tag (NFC), reads "-" and "_" as spaces and
// collapses whitespace, so "Late-Night" is "late night".
func NormalizeTag(s string) string {
	s = strings.Map(func(r rune) rune {
		if r == '-' || r == '_' {
			return ' '
		}
		return r
	}, strings.ToLower(norm.NFC.String(s)))
	return strings.Join(strings.Fields(s), " ")
}

// storedName normalizes a name given for an existing tag or alias. A name
// stored before "-" and "_" read as spaces ("lo-fi") still matches as
// written, so it can be used, renamed or removed.
func storedName(ctx context.Context, q Querier, given string) (string, error) {
	n := NormalizeTag(given)
	raw := strings.Join(strings.Fields(strings.ToLower(norm.NFC.String(given))), " ")
	if raw == n {
		return n, nil
	}
	found, err := lookupString(ctx, q, `SELECT 1 FROM tag_vocab WHERE name = ?1 UNION ALL SELECT 1 FROM tag_alias WHERE alias = ?1`, n)
	if err != nil || found != "" {
		return n, err
	}
	if found, err = lookupString(ctx, q, `SELECT 1 FROM tag_vocab WHERE name = ?1 UNION ALL SELECT 1 FROM tag_alias WHERE alias = ?1`, raw); err != nil || found == "" {
		return n, err
	}
	return raw, nil
}

var tagName = regexp.MustCompile(`^[\p{L}\p{N}][\p{L}\p{N} &']*$`)

// checkTagName rejects names a tag or alias cannot have; what is "tag" or
// "alias". name is already normalized.
func checkTagName(what, name string) error {
	switch {
	case name == "":
		return &InvalidError{Msg: what + " is empty"}
	case strings.Contains(name, ":"):
		return &InvalidError{Msg: fmt.Sprintf("%q looks like a subject, not a %s: subjects come before the tags", name, what)}
	case !tagName.MatchString(name):
		return &InvalidError{Msg: fmt.Sprintf("%s %q may only use letters, digits, spaces, & and '", what, name)}
	}
	return nil
}

// ShellQuote quotes s for a suggested command line when it needs it.
func ShellQuote(s string) string {
	if s != "" && strings.IndexFunc(s, func(r rune) bool {
		return !(r == '-' || r == '_' || r == '.' || r == '/' || r == ':' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z')
	}) < 0 {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func lookupString(ctx context.Context, q Querier, query string, args ...any) (string, error) {
	var s sql.NullString
	err := q.QueryRowContext(ctx, query, args...).Scan(&s)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return s.String, err
}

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
		SELECT v.name, v.kind, v.rank, coalesce(v.description, ''),
			(SELECT json_group_array(alias) FROM (SELECT alias FROM tag_alias a WHERE a.tag = v.name ORDER BY alias)),
			(SELECT json_group_array(name) FROM (SELECT r.name FROM tag_vocab r WHERE r.replaced_by = v.name ORDER BY r.name)),
			coalesce(u.n, 0), coalesce(v.retired_at, ''), coalesce(v.replaced_by, '')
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
		var aliases, replaces string
		if err := rows.Scan(&v.Name, &v.Kind, &rank, &v.Description, &aliases, &replaces, &v.Uses, &v.RetiredAt, &v.ReplacedBy); err != nil {
			return nil, err
		}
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
func AddVocab(ctx context.Context, db *DB, name, kind string, rank *int, description string) (VocabTag, error) {
	name = NormalizeTag(name)
	if err := checkTagName("tag", name); err != nil {
		return VocabTag{}, err
	}
	switch {
	case !slices.Contains(TagKinds, kind):
		return VocabTag{}, &InvalidError{Msg: fmt.Sprintf("--kind must be one of %s", strings.Join(TagKinds, ", "))}
	case kind == "energy" && rank == nil:
		return VocabTag{}, &InvalidError{Msg: "energy tags need --rank to place them on the scale (low 10, mid 20, high 30, peak 40)"}
	case kind != "energy" && rank != nil:
		return VocabTag{}, &InvalidError{Msg: "--rank only applies to energy tags"}
	}
	var stored VocabTag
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
		stored, err = getVocab(ctx, tx, name)
		return err
	})
	if err != nil {
		return VocabTag{}, err
	}
	return stored, nil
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
func AddAlias(ctx context.Context, db *DB, alias, tag string) (string, error) {
	alias, tag = NormalizeTag(alias), NormalizeTag(tag)
	if err := checkTagName("alias", alias); err != nil {
		return "", err
	}
	if strings.TrimSpace(tag) == "" {
		return "", &InvalidError{Msg: "tag is empty"}
	}
	var target string
	err := db.Tx(ctx, func(tx *sql.Tx) error {
		if use, what, err := nameUse(ctx, tx, alias); err != nil {
			return err
		} else if use != "" {
			return nameTaken(alias, use, what)
		}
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
		target = r.Name
		_, err = tx.ExecContext(ctx, `INSERT INTO tag_alias (alias, tag, created_at) VALUES (?, ?, ?)`, alias, target, Now())
		return err
	})
	return target, err
}

// RemoveAlias deletes an alias; judgments never store aliases, so nothing
// else changes.
func RemoveAlias(ctx context.Context, db *DB, alias string) (string, error) {
	var tag string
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
		var err error
		if tag, err = lookupString(ctx, tx, `SELECT tag FROM tag_alias WHERE alias = ?`, alias); err != nil {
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
		_, err = tx.ExecContext(ctx, `DELETE FROM tag_alias WHERE alias = ?`, alias)
		return err
	})
	return tag, err
}

// VocabChange is what renaming or dropping a tag did.
type VocabChange struct {
	Tag string `json:"tag"`
	// Action is renamed, merged (into an existing tag), deleted (never
	// used) or retired (used, so kept in the history).
	// OldName says what the old name is now: "alias" (it was never used, so
	// it became an alias of the new tag) or "retired" (kept for its
	// judgments, resolving to the new tag).
	Action  string `json:"action"`
	Into    string `json:"into,omitempty"`
	OldName string `json:"old_name,omitempty"`
	// Subjects counts subjects re-tagged or untagged, each with judgments.
	Subjects int `json:"subjects"`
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

func insertJudgment(ctx context.Context, tx *sql.Tx, s Subject, op, tag, reason, at string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO judgments (subject_type, subject_id, op, tag, reason, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		s.Type, s.ID, op, tag, nullString(reason), at)
	return err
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
	ch := VocabChange{Into: new, Action: "renamed"}
	err := db.Tx(ctx, func(tx *sql.Tx) error {
		old, err := storedName(ctx, tx, old)
		if err != nil {
			return err
		}
		ch.Tag = old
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
			use = ""
		case use == "alias":
			return nameTaken(new, use, what)
		case (use == "tag" || use == "retired") && what != kind:
			return &VocabError{Msg: fmt.Sprintf("%q is a %s tag and %q a %s tag; only tags of one kind merge", old, kind, new, what), Fix: "spindle vocab ls"}
		case use == "tag":
			ch.Action = "merged"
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
		why := ch.Action + " to " + new + ": " + strings.TrimSpace(reason)
		if ch.Action == "merged" {
			why = "merged into " + new + ": " + strings.TrimSpace(reason)
		}
		for _, s := range subs {
			current, err := currentTagKinds(ctx, tx, s)
			if err != nil {
				return err
			}
			if err := insertJudgment(ctx, tx, s, "remove", old, why, now); err != nil {
				return err
			}
			if _, has := current[new]; !has {
				if err := insertJudgment(ctx, tx, s, "add", new, why, now); err != nil {
					return err
				}
			}
		}
		ch.Subjects = len(subs)
		if used != "" {
			ch.OldName = "retired"
			_, err = tx.ExecContext(ctx, `UPDATE tag_vocab SET replaced_by = ? WHERE name = ?`, new, old)
			return err
		}
		ch.OldName = "alias"
		if _, err := tx.ExecContext(ctx, `DELETE FROM tag_vocab WHERE name = ?`, old); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO tag_alias (alias, tag, created_at) VALUES (?, ?, ?)`, old, new, now)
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
	ch := VocabChange{Action: "deleted"}
	err := db.Tx(ctx, func(tx *sql.Tx) error {
		tag, err := storedName(ctx, tx, tag)
		if err != nil {
			return err
		}
		ch.Tag = tag
		if _, _, _, err := liveTag(ctx, tx, tag); err != nil {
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
			if err := insertJudgment(ctx, tx, s, "remove", tag, "tag retired: "+strings.TrimSpace(reason), now); err != nil {
				return err
			}
		}
		ch.Subjects = len(subs)
		_, err = tx.ExecContext(ctx, `UPDATE tag_vocab SET retired_at = ? WHERE name = ?`, now, tag)
		return err
	})
	return ch, err
}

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
}

// resolveTag follows aliases and renames from a normalized name to a live
// tag.
func resolveTag(ctx context.Context, q Querier, n string) (ResolvedTag, bool, error) {
	for range 8 {
		var r ResolvedTag
		var retired bool
		var next string
		err := q.QueryRowContext(ctx, `SELECT v.name, v.kind, v.retired_at IS NOT NULL, coalesce(v.replaced_by, '') FROM tag_vocab v WHERE v.name = ?1
			UNION ALL SELECT v.name, v.kind, v.retired_at IS NOT NULL, coalesce(v.replaced_by, '') FROM tag_alias a JOIN tag_vocab v ON v.name = a.tag WHERE a.alias = ?1
			LIMIT 1`, n).Scan(&r.Name, &r.Kind, &retired, &next)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return ResolvedTag{}, false, nil
		case err != nil:
			return ResolvedTag{}, false, err
		case !retired:
			return r, true, nil
		case next == "":
			return ResolvedTag{}, false, nil
		}
		n = next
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

// Subject is a library item a judgment is about.
type Subject struct {
	Type string `json:"type" yaml:"type"`
	ID   string `json:"id" yaml:"id"`
	Name string `json:"name" yaml:"name"`
}

// URI is the subject's Spotify URI.
func (s Subject) URI() string { return "spotify:" + s.Type + ":" + s.ID }

// ResolveSubject finds a library item of the given type by ID, URI, URL or
// name, as the show commands do.
func ResolveSubject(ctx context.Context, q Querier, typ, ref string) (Subject, error) {
	var id string
	var err error
	switch typ {
	case "track":
		id, err = ResolveTrack(ctx, q, ref)
	case "artist":
		id, err = ResolveArtist(ctx, q, ref)
	case "album":
		id, err = ResolveAlbum(ctx, q, ref)
	case "playlist":
		id, err = ResolvePlaylist(ctx, q, ref)
	default:
		return Subject{}, &InvalidError{Msg: fmt.Sprintf("unknown subject type %q (types: %s)", typ, strings.Join(SubjectTypes, ", "))}
	}
	if err != nil {
		return Subject{}, err
	}
	s := Subject{Type: typ, ID: id}
	s.Name, err = subjectName(ctx, q, typ, id)
	return s, err
}

const albumArtistsSQL = `(SELECT group_concat(a.name, ', ' ORDER BY x.position) FROM album_artists x JOIN artists a ON a.id = x.artist_id WHERE x.album_id = al.id)`

func subjectName(ctx context.Context, q Querier, typ, id string) (string, error) {
	var query string
	switch typ {
	case "track":
		query = `SELECT coalesce(` + TrackArtistsSQL("t.id") + ` || ' - ', '') || t.name FROM tracks t WHERE t.id = ?`
	case "artist":
		query = `SELECT name FROM artists WHERE id = ?`
	case "album":
		query = `SELECT coalesce(` + albumArtistsSQL + ` || ' - ', '') || al.name FROM albums al WHERE al.id = ?`
	case "playlist":
		query = `SELECT name FROM playlists WHERE id = ?`
	}
	return lookupString(ctx, q, query, id)
}

// ResolveAlbum accepts an ID, URI, URL, a title, or "artist - title". A
// title that itself contains " - " is tried whole if the split finds nothing.
func ResolveAlbum(ctx context.Context, q Querier, ref string) (string, error) {
	if a, t, ok := strings.Cut(ref, " - "); ok {
		id, err := resolveAlbum(ctx, q, ref, strings.TrimSpace(a), strings.TrimSpace(t))
		var nf *NotFoundError
		if !errors.As(err, &nf) || nf.ByID {
			return id, err
		}
	}
	return resolveAlbum(ctx, q, ref, "", strings.TrimSpace(ref))
}

func resolveAlbum(ctx context.Context, q Querier, ref, artist, title string) (string, error) {
	return resolve(ctx, q, "album", "albums", ref, func(exact bool) (*sql.Rows, error) {
		cmp, tv, av := `fold(al.name) = fold(?)`, title, artist
		acmp := `fold(a.name) = fold(?)`
		if !exact {
			cmp, tv, av = `fold(al.name) LIKE fold(?) ESCAPE '\'`, likePattern(title), likePattern(artist)
			acmp = `fold(a.name) LIKE fold(?) ESCAPE '\'`
		}
		where, args := cmp, []any{tv}
		if artist != "" {
			where += ` AND EXISTS (SELECT 1 FROM album_artists x JOIN artists a ON a.id = x.artist_id WHERE x.album_id = al.id AND ` + acmp + `)`
			args = append(args, av)
		}
		args = append(args, maxCandidates)
		return q.QueryContext(ctx, `SELECT al.id, coalesce(`+albumArtistsSQL+` || ' - ', '') || al.name || coalesce(' (' || substr(al.release_date, 1, 4) || ')', '')
			FROM albums al LEFT JOIN saved_albums s ON s.album_id = al.id
			WHERE `+where+` ORDER BY s.added_at IS NULL, al.name LIMIT ?`, args...)
	})
}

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

// AddNotes records the same free-text note on each subject that prepare
// resolves, in one transaction with the resolution, returning the subjects
// and the judgment IDs. If prepare fails, nothing is recorded and its error
// is returned as is.
func AddNotes(ctx context.Context, db *DB, text string, prepare func(q Querier) ([]Subject, error)) ([]Subject, []int64, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil, nil, &InvalidError{Msg: "the note is empty"}
	}
	var subjects []Subject
	var ids []int64
	err := db.Tx(ctx, func(tx *sql.Tx) error {
		subs, err := prepare(tx)
		if err != nil {
			return err
		}
		now := Now()
		written := make([]int64, 0, len(subs))
		for _, s := range subs {
			res, err := tx.ExecContext(ctx, `INSERT INTO judgments (subject_type, subject_id, op, note, created_at) VALUES (?, ?, 'note', ?, ?)`,
				s.Type, s.ID, text, now)
			if err != nil {
				return err
			}
			id, err := res.LastInsertId()
			if err != nil {
				return err
			}
			written = append(written, id)
		}
		subjects, ids = subs, written
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	return subjects, ids, nil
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
