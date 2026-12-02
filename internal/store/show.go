package store

import (
	"context"
	"database/sql"
	"encoding/json"
)

type Ref struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type PlaylistRef struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Position int    `json:"position"`
}

type TrackDetail struct {
	ID          string        `json:"id"`
	URI         string        `json:"uri"`
	Name        string        `json:"name"`
	Artists     []Ref         `json:"artists"`
	Album       Ref           `json:"album"`
	ReleaseDate string        `json:"release_date,omitempty"`
	DurationMS  int           `json:"duration_ms"`
	Explicit    bool          `json:"explicit"`
	ISRC        string        `json:"isrc,omitempty"`
	SavedAt     string        `json:"saved_at,omitempty"`
	Playlists   []PlaylistRef `json:"playlists"`
}

func refs(rows *sql.Rows, err error) ([]Ref, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Ref{}
	for rows.Next() {
		var r Ref
		if err := rows.Scan(&r.ID, &r.Name); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func GetTrack(ctx context.Context, q Querier, id string) (*TrackDetail, error) {
	var t TrackDetail
	var albumID, albumName, release, isrc, saved sql.NullString
	var explicit int
	err := q.QueryRowContext(ctx, `SELECT t.id, t.name, t.album_id, al.name, al.release_date, t.duration_ms, t.explicit, t.isrc, s.added_at
		FROM tracks t
		LEFT JOIN albums al ON al.id = t.album_id
		LEFT JOIN saved_tracks s ON s.track_id = t.id
		WHERE t.id = ?`, id).Scan(&t.ID, &t.Name, &albumID, &albumName, &release, &t.DurationMS, &explicit, &isrc, &saved)
	if err != nil {
		return nil, err
	}
	t.URI = "spotify:track:" + t.ID
	t.Album = Ref{ID: albumID.String, Name: albumName.String}
	t.ReleaseDate, t.ISRC, t.SavedAt, t.Explicit = release.String, isrc.String, saved.String, explicit == 1
	if t.Artists, err = refs(q.QueryContext(ctx, `SELECT a.id, a.name FROM track_artists ta JOIN artists a ON a.id = ta.artist_id
		WHERE ta.track_id = ? ORDER BY ta.position`, id)); err != nil {
		return nil, err
	}
	rows, err := q.QueryContext(ctx, `SELECT playlist_id, playlist_name, position FROM playlist_current WHERE track_id = ? ORDER BY playlist_name, position`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	t.Playlists = []PlaylistRef{}
	for rows.Next() {
		var p PlaylistRef
		if err := rows.Scan(&p.ID, &p.Name, &p.Position); err != nil {
			return nil, err
		}
		t.Playlists = append(t.Playlists, p)
	}
	return &t, rows.Err()
}

type ArtistDetail struct {
	ID          string   `json:"id"`
	URI         string   `json:"uri"`
	Name        string   `json:"name"`
	Genres      []string `json:"genres"`
	Followed    bool     `json:"followed"`
	FetchedAt   string   `json:"fetched_at,omitempty"`
	SavedTracks int      `json:"saved_tracks"`
	SavedAlbums int      `json:"saved_albums"`
	Tracks      []Ref    `json:"tracks"`
	TrackCount  int      `json:"track_count"`
}

// GetArtist returns an artist with up to limit of their tracks in the
// library (saved first, then by name).
func GetArtist(ctx context.Context, q Querier, id string, limit int) (*ArtistDetail, error) {
	var a ArtistDetail
	var genres string
	var fetched sql.NullString
	var followed int
	err := q.QueryRowContext(ctx, `SELECT a.id, a.name, a.genres, a.fetched_at,
			EXISTS (SELECT 1 FROM followed_artists f WHERE f.artist_id = a.id),
			(SELECT count(*) FROM saved_tracks s JOIN track_artists ta ON ta.track_id = s.track_id WHERE ta.artist_id = a.id),
			(SELECT count(*) FROM saved_albums s JOIN album_artists aa ON aa.album_id = s.album_id WHERE aa.artist_id = a.id),
			(SELECT count(DISTINCT ta.track_id) FROM track_artists ta WHERE ta.artist_id = a.id)
		FROM artists a WHERE a.id = ?`, id).Scan(&a.ID, &a.Name, &genres, &fetched, &followed, &a.SavedTracks, &a.SavedAlbums, &a.TrackCount)
	if err != nil {
		return nil, err
	}
	a.URI = "spotify:artist:" + a.ID
	a.FetchedAt, a.Followed = fetched.String, followed == 1
	a.Genres = []string{}
	if err := json.Unmarshal([]byte(genres), &a.Genres); err != nil {
		return nil, err
	}
	a.Tracks, err = refs(q.QueryContext(ctx, `SELECT DISTINCT t.id, t.name FROM track_artists ta
		JOIN tracks t ON t.id = ta.track_id
		LEFT JOIN saved_tracks s ON s.track_id = t.id
		WHERE ta.artist_id = ? ORDER BY s.added_at IS NULL, s.added_at DESC, t.name LIMIT ?`, id, limit))
	return &a, err
}

type PlaylistEntry struct {
	Position int    `json:"position"`
	URI      string `json:"uri"`
	TrackID  string `json:"track_id,omitempty"`
	Name     string `json:"name"`
	Artists  string `json:"artists"`
	AddedAt  string `json:"added_at,omitempty"`
}

type PlaylistDetail struct {
	ID               string          `json:"id"`
	URI              string          `json:"uri"`
	Name             string          `json:"name"`
	Description      string          `json:"description"`
	OwnerID          string          `json:"owner_id"`
	Public           *bool           `json:"public"`
	Collaborative    bool            `json:"collaborative"`
	Managed          bool            `json:"managed"`
	CreatedBySpindle bool            `json:"created_by_spindle"`
	SnapshotID       string          `json:"snapshot_id"`
	Snapshots        int             `json:"snapshots"`
	Total            int             `json:"total"`
	FetchedAt        string          `json:"fetched_at,omitempty"`
	RemovedAt        string          `json:"removed_at,omitempty"`
	Items            []PlaylistEntry `json:"items"`
}

// GetPlaylist returns a playlist and its first limit current items
// (limit <= 0 returns all).
func GetPlaylist(ctx context.Context, q Querier, id string, limit int) (*PlaylistDetail, error) {
	var p PlaylistDetail
	var public sql.NullInt64
	var snap, fetched, removed sql.NullString
	var collab, managed, created int
	err := q.QueryRowContext(ctx, `SELECT id, name, description, owner_id, public, collaborative, managed, created_by_spindle,
			snapshot_id, fetched_at, removed_at,
			(SELECT count(*) FROM playlist_snapshots s WHERE s.playlist_id = p.id),
			(SELECT count(*) FROM playlist_items i WHERE i.playlist_id = p.id AND i.snapshot_id = p.snapshot_id)
		FROM playlists p WHERE id = ?`, id).Scan(&p.ID, &p.Name, &p.Description, &p.OwnerID, &public, &collab, &managed, &created,
		&snap, &fetched, &removed, &p.Snapshots, &p.Total)
	if err != nil {
		return nil, err
	}
	p.URI = "spotify:playlist:" + p.ID
	if public.Valid {
		b := public.Int64 == 1
		p.Public = &b
	}
	p.Collaborative, p.Managed, p.CreatedBySpindle = collab == 1, managed == 1, created == 1
	p.SnapshotID, p.FetchedAt, p.RemovedAt = snap.String, fetched.String, removed.String
	if limit <= 0 {
		limit = -1
	}
	rows, err := q.QueryContext(ctx, `SELECT pi.position, pi.uri, pi.track_id, coalesce(t.name, ''),
			coalesce(`+TrackArtistsSQL("pi.track_id")+`, ''), pi.added_at
		FROM playlist_items pi
		LEFT JOIN tracks t ON t.id = pi.track_id
		WHERE pi.playlist_id = ? AND pi.snapshot_id = ?
		ORDER BY pi.position LIMIT ?`, id, p.SnapshotID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	p.Items = []PlaylistEntry{}
	for rows.Next() {
		var e PlaylistEntry
		var trackID, added sql.NullString
		if err := rows.Scan(&e.Position, &e.URI, &trackID, &e.Name, &e.Artists, &added); err != nil {
			return nil, err
		}
		e.TrackID, e.AddedAt = trackID.String, added.String
		p.Items = append(p.Items, e)
	}
	return &p, rows.Err()
}
