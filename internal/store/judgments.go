package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"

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
