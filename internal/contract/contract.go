// Package contract holds spindle's machine contract in code: the result
// and error documents, timestamps, lists, error codes and exit codes, and
// the manifest. The JSON Schemas in schemas/ are the source of truth; tests
// check this package against them. See docs/contract/README.md.
package contract

import (
	"time"

	"github.com/michaelyang12/spindle/schemas"
)

// Version is the contract this binary implements. The -dev suffix marks a
// binary partway through implementing it (docs/contract/migration-2.0.md).
const Version = "2.0.0-dev"

// MatchKeyVersion is the version of the match-key algorithm
// (docs/contract/matching.md).
const MatchKeyVersion = 2

// ErrorSchema is the URN of the error document.
const ErrorSchema = "urn:spindle:error:2"

// timeLayout is RFC 3339 in UTC with exactly three fractional digits.
const timeLayout = "2006-01-02T15:04:05.000Z"

// Time formats t as a contract timestamp.
func Time(t time.Time) string { return t.UTC().Format(timeLayout) }

// TimeOrNull formats t, or returns nil for the zero time.
func TimeOrNull(t time.Time) *string {
	if t.IsZero() {
		return nil
	}
	s := Time(t)
	return &s
}

// ParseTime reads a contract timestamp, or any RFC 3339 time.
func ParseTime(s string) (time.Time, error) {
	return time.Parse(time.RFC3339Nano, s)
}

// Meta is the evaluation context of a result.
type Meta struct {
	AsOf        string     `json:"as_of"`
	GeneratedAt string     `json:"generated_at"`
	Freshness   *Freshness `json:"freshness"`
}

// Freshness reports, per data kind, how old the data a result draws on is
// (guarantee G1). Kinds holds only the kinds the command reads.
type Freshness struct {
	Kinds map[string]any `json:"kinds"`
}

// Document is a result document: what a command prints on stdout when it
// exits 0 with --json.
type Document struct {
	Schema   string `json:"schema"`
	Contract string `json:"contract"`
	Meta     Meta   `json:"meta"`
	Data     any    `json:"data"`
}

// NewDocument wraps data in a result document for the named output schema.
// asOf is the evaluation time and now the time the document is generated.
func NewDocument(schema string, data any, asOf, now time.Time, fresh *Freshness) Document {
	return Document{
		Schema:   schemas.OutputURN(schema),
		Contract: Version,
		Meta:     Meta{AsOf: Time(asOf), GeneratedAt: Time(now), Freshness: fresh},
		Data:     data,
	}
}

// List is the contract's list page (docs/contract/README.md#list).
type List[T any] struct {
	Items      []T      `json:"items"`
	Total      int      `json:"total"`
	Limit      *int     `json:"limit"`
	Offset     int      `json:"offset"`
	NextOffset *int     `json:"next_offset"`
	Order      []string `json:"order"`
}

// Page cuts one page from all, which must already be in the declared order.
// limit 0 means no cap.
func Page[T any](all []T, limit, offset int, order []string) List[T] {
	total := len(all)
	start := min(offset, total)
	end := total
	if limit > 0 {
		end = min(start+limit, total)
	}
	items := append([]T{}, all[start:end]...)
	return NewList(items, total, limit, offset, order)
}

// NewList builds a page from items already cut by the caller (for example
// by SQL LIMIT and OFFSET), given the total before cutting.
func NewList[T any](items []T, total, limit, offset int, order []string) List[T] {
	if items == nil {
		items = []T{}
	}
	if order == nil {
		order = []string{}
	}
	var next *int
	if end := offset + len(items); end < total && len(items) > 0 {
		next = &end
	}
	l := limit
	return List[T]{Items: items, Total: total, Limit: &l, Offset: offset, NextOffset: next, Order: order}
}

// Complete is a List that is always returned whole.
func Complete[T any](items []T, order []string) List[T] {
	return NewList(items, len(items), 0, 0, order)
}

// StoredTime converts a timestamp as the database stores it (RFC 3339) to
// the contract's form; a value that does not parse is returned unchanged.
func StoredTime(s string) string {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return s
	}
	return Time(t)
}

// StoredTimeOrNull is StoredTime, or nil for "".
func StoredTimeOrNull(s string) *string {
	if s == "" {
		return nil
	}
	t := StoredTime(s)
	return &t
}
