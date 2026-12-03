package store

import (
	"context"
	"database/sql"
	"math"
	"slices"

	"github.com/michaelyang12/spindle/internal/contract"
)

// Helpers shared by profile and top: paging, entity references and
// genres in the contract's shapes.

// Paging is a --limit (0 means no cap) and --offset pair.
type Paging struct {
	Limit  int
	Offset int
}

func (p Paging) sqlLimit() int {
	if p.Limit <= 0 {
		return -1
	}
	return p.Limit
}

// pageQuery reads one page: countSQL gives the total before paging,
// listSQL (with LIMIT and OFFSET appended) the rows, each read by scan.
// Rows are closed before it returns, so callers may query again while
// turning them into entities.
func pageQuery[R any](ctx context.Context, q Querier, countSQL string, countArgs []any, listSQL string, listArgs []any,
	pg Paging, scan func(*sql.Rows) (R, error)) ([]R, int, error) {
	var total int
	if err := q.QueryRowContext(ctx, countSQL, countArgs...).Scan(&total); err != nil {
		return nil, 0, err
	}
	args := append(slices.Clone(listArgs), pg.sqlLimit(), pg.Offset)
	out, err := scanAll(ctx, q, listSQL+` LIMIT ? OFFSET ?`, args, scan)
	return out, total, err
}

// scanAll runs a query and reads every row with scan.
func scanAll[R any](ctx context.Context, q Querier, query string, args []any, scan func(*sql.Rows) (R, error)) ([]R, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []R{}
	for rows.Next() {
		r, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// mapEach turns every row into an output item, stopping at the first
// error.
func mapEach[R, T any](in []R, f func(R) (T, error)) ([]T, error) {
	out := make([]T, 0, len(in))
	for _, r := range in {
		t, err := f(r)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, nil
}

// trackRef is a stored track's closed reference.
func trackRef(ctx context.Context, q Querier, id string) (contract.TrackRef, error) {
	e, err := TrackEntity(ctx, q, id)
	return e.TrackRef, err
}

// Genre sources (urn:spindle:profile:2#/$defs/ArtistGenres).
const (
	GenreSourceTag     = "tag"
	GenreSourceSpotify = "spotify"
)

// ArtistGenres are up to three genres of an artist: its genre tags (by
// tag) when it has any, else Spotify's genres in Spotify's order.
// GenreSource is nil exactly when Genres is empty.
type ArtistGenres struct {
	Genres      []string `json:"genres"`
	GenreSource *string  `json:"genre_source"`
}

// artistGenres reads an artist's genres.
func artistGenres(ctx context.Context, q Querier, id string) (ArtistGenres, error) {
	scanString := func(r *sql.Rows) (string, error) {
		var s string
		return s, r.Scan(&s)
	}
	tags, err := scanAll(ctx, q, `SELECT tag FROM current_tags
		WHERE subject_type = 'artist' AND subject_id = ? AND kind = 'genre' ORDER BY tag LIMIT 3`, []any{id}, scanString)
	if err != nil {
		return ArtistGenres{}, err
	}
	if len(tags) > 0 {
		src := GenreSourceTag
		return ArtistGenres{Genres: tags, GenreSource: &src}, nil
	}
	spot, err := scanAll(ctx, q, `SELECT j.value FROM artists a, json_each(a.genres) j
		WHERE a.id = ? AND j.type = 'text' AND j.value <> '' ORDER BY j.key LIMIT 3`, []any{id}, scanString)
	if err != nil {
		return ArtistGenres{}, err
	}
	if len(spot) == 0 {
		return ArtistGenres{Genres: []string{}}, nil
	}
	src := GenreSourceSpotify
	return ArtistGenres{Genres: spot, GenreSource: &src}, nil
}

// affinityRow is a track ID with its affinity, as affinitySQL selects it.
type affinityRow struct {
	trackID  string
	affinity contract.Affinity
}

// scanAffinityRow reads a row of (track ID, affinitySQL) and rounds the
// score and every component to 3 decimals.
func scanAffinityRow(r *sql.Rows) (affinityRow, error) {
	var out affinityRow
	a := &out.affinity
	c := &a.Components
	if err := r.Scan(&out.trackID, &a.Score, &c.Saved, &c.Playlists, &c.SavedAlbum, &c.FollowedArtist,
		&c.TopShort, &c.TopMedium, &c.TopLong, &c.Plays); err != nil {
		return out, err
	}
	a.Max = contract.AffinityMax
	for _, v := range []*float64{&a.Score, &c.Saved, &c.Playlists, &c.SavedAlbum, &c.FollowedArtist, &c.TopShort, &c.TopMedium, &c.TopLong, &c.Plays} {
		*v = math.Round(*v*1000) / 1000
	}
	return out, nil
}
