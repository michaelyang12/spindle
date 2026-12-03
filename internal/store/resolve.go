package store

import (
	"context"
	"database/sql"
	"errors"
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

func exists(ctx context.Context, q Querier, table, id string) (bool, error) {
	var x int
	err := q.QueryRowContext(ctx, `SELECT 1 FROM `+table+` WHERE id = ?`, id).Scan(&x)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

const maxCandidates = 10

func resolve(ctx context.Context, q Querier, kind, table, ref string, search func(exact bool) (*sql.Rows, error)) (string, error) {
	if id, ok := ParseRef(kind, ref); ok {
		found, err := exists(ctx, q, table, id)
		if err != nil {
			return "", err
		}
		if found {
			return id, nil
		}
		return "", &NotFoundError{Kind: kind, Query: ref, ByID: true, Match: EmptyMatch(kind, ref, true)}
	}
	for _, exact := range []bool{true, false} {
		rows, err := search(exact)
		if err != nil {
			return "", err
		}
		var cands []Candidate
		for rows.Next() {
			var c Candidate
			if err := rows.Scan(&c.ID, &c.Label); err != nil {
				rows.Close()
				return "", err
			}
			cands = append(cands, c)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return "", err
		}
		switch {
		case len(cands) == 1:
			return cands[0].ID, nil
		case len(cands) > 1:
			m, err := matchOf(ctx, q, kind, ref, cands, exact)
			if err != nil {
				return "", err
			}
			return "", &AmbiguousError{Kind: kind, Query: ref, Candidates: cands, Match: m}
		}
	}
	return "", &NotFoundError{Kind: kind, Query: ref, Match: EmptyMatch(kind, ref, false)}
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

var trackLabel = `t.name || ' - ' || coalesce(` + TrackArtistsSQL("t.id") + `, '')`

// ResolveTrack accepts an ID, URI, URL, a title, or "artist - title". A
// title that itself contains " - " is tried whole if the split finds nothing.
func ResolveTrack(ctx context.Context, q Querier, ref string) (string, error) {
	if a, t, ok := strings.Cut(ref, " - "); ok {
		id, err := resolveTrack(ctx, q, ref, strings.TrimSpace(a), strings.TrimSpace(t))
		var nf *NotFoundError
		if !errors.As(err, &nf) {
			return id, err
		}
	}
	return resolveTrack(ctx, q, ref, "", strings.TrimSpace(ref))
}

func resolveTrack(ctx context.Context, q Querier, ref, artist, title string) (string, error) {
	return resolve(ctx, q, "track", "tracks", ref, func(exact bool) (*sql.Rows, error) {
		cmp, tv, av := `fold(t.name) = fold(?)`, title, artist
		acmp := `fold(a.name) = fold(?)`
		if !exact {
			cmp, tv, av = `fold(t.name) LIKE fold(?) ESCAPE '\'`, likePattern(title), likePattern(artist)
			acmp = `fold(a.name) LIKE fold(?) ESCAPE '\'`
		}
		where, args := cmp, []any{tv}
		if artist != "" {
			where += ` AND EXISTS (SELECT 1 FROM track_artists ta JOIN artists a ON a.id = ta.artist_id WHERE ta.track_id = t.id AND ` + acmp + `)`
			args = append(args, av)
		}
		args = append(args, maxCandidates)
		return q.QueryContext(ctx, `SELECT t.id, `+trackLabel+` FROM tracks t
			LEFT JOIN saved_tracks s ON s.track_id = t.id
			WHERE `+where+` ORDER BY s.added_at IS NULL, t.name LIMIT ?`, args...)
	})
}

func ResolveArtist(ctx context.Context, q Querier, ref string) (string, error) {
	return resolve(ctx, q, "artist", "artists", ref, func(exact bool) (*sql.Rows, error) {
		if exact {
			return q.QueryContext(ctx, `SELECT id, name FROM artists WHERE fold(name) = fold(?) ORDER BY name LIMIT ?`, ref, maxCandidates)
		}
		return q.QueryContext(ctx, `SELECT id, name FROM artists WHERE fold(name) LIKE fold(?) ESCAPE '\' ORDER BY name LIMIT ?`, likePattern(ref), maxCandidates)
	})
}

// ResolvePlaylist matches only playlists still in the library.
func ResolvePlaylist(ctx context.Context, q Querier, ref string) (string, error) {
	return resolve(ctx, q, "playlist", "playlists", ref, func(exact bool) (*sql.Rows, error) {
		if exact {
			return q.QueryContext(ctx, `SELECT id, name FROM playlists WHERE removed_at IS NULL AND fold(name) = fold(?) ORDER BY name LIMIT ?`, ref, maxCandidates)
		}
		return q.QueryContext(ctx, `SELECT id, name FROM playlists WHERE removed_at IS NULL AND fold(name) LIKE fold(?) ESCAPE '\' ORDER BY name LIMIT ?`, likePattern(ref), maxCandidates)
	})
}
