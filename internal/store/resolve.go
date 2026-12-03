package store

import (
	"context"
	"database/sql"
	"fmt"
	"github.com/michaelyang12/spindle/internal/contract"
	"net/url"
	"regexp"
	"strings"

	"github.com/michaelyang12/spindle/internal/spotify"
)

// Querier is satisfied by *sql.DB, *sql.Tx and *DB.
type Querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

type Candidate struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

type NotFoundError struct {
	Kind  string
	Query string
	// ByID is set when Query was an ID or URI rather than a name.
	ByID bool
	// Match is the lookup's match result, when it was a subject lookup.
	Match *contract.MatchResult
}

func (e *NotFoundError) Error() string {
	return fmt.Sprintf("no %s in the local library matches %q", e.Kind, e.Query)
}

type AmbiguousError struct {
	Kind       string
	Query      string
	Candidates []Candidate
	// Match is the lookup's match result.
	Match *contract.MatchResult
}

func (e *AmbiguousError) Error() string {
	return fmt.Sprintf("%q matches %d %ss; pass an ID", e.Query, len(e.Candidates), e.Kind)
}

var base62ID = regexp.MustCompile(`^[0-9A-Za-z]{22}$`)

// ParseRef extracts a Spotify ID of the given kind from a URI, an
// open.spotify.com URL or a bare ID. ok is false for anything else.
func ParseRef(kind, ref string) (id string, ok bool) {
	ref = strings.TrimSpace(ref)
	if k, id, isURI := spotify.ParseURI(ref); isURI {
		return id, k == kind
	}
	if u, err := url.Parse(ref); err == nil && strings.HasSuffix(u.Host, "spotify.com") {
		parts := strings.Split(strings.Trim(u.Path, "/"), "/")
		for i := 0; i+1 < len(parts); i++ {
			if parts[i] == kind {
				return parts[i+1], true
			}
		}
		return "", false
	}
	if base62ID.MatchString(ref) {
		return ref, true
	}
	return "", false
}

func likePattern(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return "%" + r.Replace(s) + "%"
}

// TrackArtistsSQL is a scalar subquery giving the comma-separated artists of
// the track whose id is the expression idExpr.
func TrackArtistsSQL(idExpr string) string {
	return `(SELECT group_concat(a.name, ', ' ORDER BY ta.position) FROM track_artists ta JOIN artists a ON a.id = ta.artist_id WHERE ta.track_id = ` + idExpr + `)`
}

// ResolveTrack accepts an ID, URI, URL, a title, or "artist - title"
// (docs/contract/matching.md); it returns the unique match.
func ResolveTrack(ctx context.Context, q Querier, ref string) (string, error) {
	id, _, err := Lookup(ctx, q, "track", ref, "")
	return id, err
}

// ResolveArtist accepts an ID, URI, URL or a name.
func ResolveArtist(ctx context.Context, q Querier, ref string) (string, error) {
	id, _, err := Lookup(ctx, q, "artist", ref, "")
	return id, err
}

// ResolvePlaylist matches only playlists still in the library.
func ResolvePlaylist(ctx context.Context, q Querier, ref string) (string, error) {
	id, _, err := Lookup(ctx, q, "playlist", ref, "")
	return id, err
}
