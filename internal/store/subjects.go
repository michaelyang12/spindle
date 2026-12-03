package store

import (
	"context"
	"fmt"
	"strings"
)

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

// ResolveAlbum accepts an ID, URI, URL, a title, or "artist - title".
func ResolveAlbum(ctx context.Context, q Querier, ref string) (string, error) {
	id, _, err := Lookup(ctx, q, "album", ref, "")
	return id, err
}
