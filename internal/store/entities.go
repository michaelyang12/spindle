package store

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"strconv"

	"github.com/michaelyang12/spindle/internal/contract"
	"github.com/michaelyang12/spindle/internal/spotify"
)

// Entity loaders build the contract's entity shapes from stored rows.

// ArtistRefs gives the credited artists of a track ("track_artists") or an
// album ("album_artists"), in credit order.
func ArtistRefs(ctx context.Context, q Querier, table, id string) ([]contract.ArtistRef, error) {
	col := "track_id"
	if table == "album_artists" {
		col = "album_id"
	}
	rows, err := q.QueryContext(ctx, `SELECT a.id, a.name FROM `+table+` x JOIN artists a ON a.id = x.artist_id
		WHERE x.`+col+` = ? ORDER BY x.position, a.id`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []contract.ArtistRef{}
	for rows.Next() {
		var aid, name string
		if err := rows.Scan(&aid, &name); err != nil {
			return nil, err
		}
		out = append(out, contract.NewArtistRef(aid, name))
	}
	return out, rows.Err()
}

// releaseYear reads the year of a Spotify release date (YYYY, YYYY-MM or
// YYYY-MM-DD); 0 when unknown.
func releaseYear(date sql.NullString) int {
	if !date.Valid || len(date.String) < 4 {
		return 0
	}
	y, err := strconv.Atoi(date.String[:4])
	if err != nil {
		return 0
	}
	return y
}

// TrackEntity loads a track with its credits, album, saved flag and
// affinity (rounded to 3 decimals).
func TrackEntity(ctx context.Context, q Querier, id string) (contract.TrackEntity, error) {
	var (
		e        contract.TrackEntity
		albumID  sql.NullString
		album    sql.NullString
		date     sql.NullString
		dur      sql.NullInt64
		saved    bool
		affinity sql.NullFloat64
	)
	err := q.QueryRowContext(ctx, `SELECT t.name, t.album_id, al.name, al.release_date, t.duration_ms,
			EXISTS (SELECT 1 FROM saved_tracks s WHERE s.track_id = t.id),
			(SELECT score FROM track_affinity f WHERE f.track_id = t.id)
		FROM tracks t LEFT JOIN albums al ON al.id = t.album_id WHERE t.id = ?`, id).
		Scan(&e.Name, &albumID, &album, &date, &dur, &saved, &affinity)
	if err != nil {
		return e, err
	}
	e.Type, e.ID, e.URI, e.Saved = "track", id, "spotify:track:"+id, saved
	if albumID.Valid && album.Valid {
		b := contract.NewAlbumBrief(albumID.String, album.String, releaseYear(date))
		e.Album = &b
	}
	if dur.Valid {
		d := int(dur.Int64)
		e.DurationMS = &d
	}
	if affinity.Valid {
		a := math.Round(affinity.Float64*1000) / 1000
		e.Affinity = &a
	}
	e.Artists, err = ArtistRefs(ctx, q, "track_artists", id)
	return e, err
}

// ArtistEntity loads an artist with its followed flag and saved track
// count.
func ArtistEntity(ctx context.Context, q Querier, id string) (contract.ArtistEntity, error) {
	var e contract.ArtistEntity
	var name string
	err := q.QueryRowContext(ctx, `SELECT a.name,
			EXISTS (SELECT 1 FROM followed_artists f WHERE f.artist_id = a.id),
			(SELECT count(DISTINCT s.track_id) FROM saved_tracks s JOIN track_artists ta ON ta.track_id = s.track_id WHERE ta.artist_id = a.id)
		FROM artists a WHERE a.id = ?`, id).Scan(&name, &e.Followed, &e.SavedTrackCount)
	e.ArtistRef = contract.NewArtistRef(id, name)
	return e, err
}

// AlbumEntity loads an album with its credits and saved flag.
func AlbumEntity(ctx context.Context, q Querier, id string) (contract.AlbumEntity, error) {
	var e contract.AlbumEntity
	var name string
	var date sql.NullString
	err := q.QueryRowContext(ctx, `SELECT al.name, al.release_date,
			EXISTS (SELECT 1 FROM saved_albums s WHERE s.album_id = al.id)
		FROM albums al WHERE al.id = ?`, id).Scan(&name, &date, &e.Saved)
	if err != nil {
		return e, err
	}
	e.AlbumBrief = contract.NewAlbumBrief(id, name, releaseYear(date))
	e.Artists, err = ArtistRefs(ctx, q, "album_artists", id)
	return e, err
}

// PlaylistRefOf loads a playlist reference.
func PlaylistRefOf(ctx context.Context, q Querier, id string) (contract.PlaylistRef, error) {
	p := contract.PlaylistRef{Type: "playlist", ID: id, URI: "spotify:playlist:" + id}
	var public sql.NullBool
	err := q.QueryRowContext(ctx, `SELECT name, managed, total, public FROM playlists WHERE id = ?`, id).
		Scan(&p.Name, &p.Managed, &p.TrackCount, &public)
	if public.Valid {
		b := public.Bool
		p.Public = &b
	}
	return p, err
}

// Entity loads the candidate entity of a subject type; ok is false when no
// such row is stored.
func Entity(ctx context.Context, q Querier, kind, id string) (e any, ok bool, err error) {
	switch kind {
	case "track":
		e, err = TrackEntity(ctx, q, id)
	case "artist":
		e, err = ArtistEntity(ctx, q, id)
	case "album":
		e, err = AlbumEntity(ctx, q, id)
	case "playlist":
		e, err = PlaylistRefOf(ctx, q, id)
	default:
		return nil, false, nil
	}
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	return e, err == nil, err
}

// SpotifyTrackRef is a track from a Spotify response as a TrackRef.
func SpotifyTrackRef(t spotify.Track) contract.TrackRef {
	artists := make([]contract.ArtistRef, len(t.Artists))
	for i, a := range t.Artists {
		artists[i] = contract.NewArtistRef(a.ID, a.Name)
	}
	year := 0
	if d := t.Album.ReleaseDate; len(d) >= 4 {
		year, _ = strconv.Atoi(d[:4])
	}
	ref := contract.TrackRef{Type: "track", ID: t.ID, URI: spotify.TrackURI(t.ID), Name: t.Name, Artists: artists}
	if t.Album.ID != "" {
		album := contract.NewAlbumBrief(t.Album.ID, t.Album.Name, year)
		ref.Album = &album
	}
	if t.DurationMS > 0 {
		d := t.DurationMS
		ref.DurationMS = &d
	}
	return ref
}

// SubjectRef is the closed reference of a judged subject (a TrackRef,
// ArtistRef, AlbumRef or PlaylistRef), as urn:spindle:common:2#/$defs/Subject
// describes it. ok is false when the subject is not in the library.
func SubjectRef(ctx context.Context, q Querier, typ, id string) (ref any, ok bool, err error) {
	e, ok, err := Entity(ctx, q, typ, id)
	if err != nil || !ok {
		return nil, ok, err
	}
	switch x := e.(type) {
	case contract.TrackEntity:
		return x.TrackRef, true, nil
	case contract.ArtistEntity:
		return x.ArtistRef, true, nil
	case contract.AlbumEntity:
		return x.AlbumRef, true, nil
	}
	return e, true, nil
}

// SubjectRefOr is SubjectRef, falling back to a bare reference for a
// subject no longer in the library (judgments outlive library items).
func SubjectRefOr(ctx context.Context, q Querier, typ, id string) (any, error) {
	ref, ok, err := SubjectRef(ctx, q, typ, id)
	if err != nil || ok {
		return ref, err
	}
	uri := "spotify:" + typ + ":" + id
	switch typ {
	case "track":
		return contract.TrackRef{Type: typ, ID: id, URI: uri, Name: "", Artists: []contract.ArtistRef{}}, nil
	case "artist":
		return contract.NewArtistRef(id, ""), nil
	case "album":
		return contract.AlbumRef{AlbumBrief: contract.NewAlbumBrief(id, "", 0), Artists: []contract.ArtistRef{}}, nil
	}
	return contract.PlaylistRef{Type: typ, ID: id, URI: uri}, nil
}
