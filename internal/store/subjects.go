package store

import (
	"context"
	"fmt"
	"github.com/michaelyang12/spindle/internal/contract"
	"slices"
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
	s, _, err := LookupSubject(ctx, q, typ, ref)
	return s, err
}

// LookupSubject is ResolveSubject, also returning the match that chose the
// subject (status unique).
func LookupSubject(ctx context.Context, q Querier, typ, ref string) (Subject, *contract.MatchResult, error) {
	if !slices.Contains(SubjectTypes, typ) {
		return Subject{}, nil, &InvalidError{Msg: fmt.Sprintf("unknown subject type %q (types: %s)", typ, strings.Join(SubjectTypes, ", "))}
	}
	id, m, err := Lookup(ctx, q, typ, ref, "")
	if err != nil {
		return Subject{}, m, err
	}
	s := Subject{Type: typ, ID: id}
	s.Name, err = subjectName(ctx, q, typ, id)
	return s, m, err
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
