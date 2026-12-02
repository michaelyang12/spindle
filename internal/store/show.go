package store

import (
	"context"
	"database/sql"
	"encoding/json"
)

// List is the JSON shape of every list that can be cut short: the items
// shown, how many exist, and a hint when some were left out.
type List[T any] struct {
	Items []T    `json:"items"`
	Total int    `json:"total"`
	Shown int    `json:"shown"`
	Hint  string `json:"hint,omitempty"`
}

// NewList wraps items; hint is kept only when total exceeds what is shown.
func NewList[T any](items []T, total int, hint string) List[T] {
	if items == nil {
		items = []T{}
	}
	l := List[T]{Items: items, Total: total, Shown: len(items)}
	if total > len(items) {
		l.Hint = hint
	}
	return l
}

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
	Plays       int           `json:"plays"`
	LastPlayed  string        `json:"last_played,omitempty"`
	Affinity    float64       `json:"affinity"`
	// LastfmTags are Last.fm's top tags for the track (from sync).
	LastfmTags []TagCount `json:"lastfm_tags"`
	// Tags and Notes are judgments recorded with spindle tag and note.
	Tags  []CurrentTag `json:"tags"`
	Notes []Note       `json:"notes"`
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
	var last sql.NullString
	if err := q.QueryRowContext(ctx, `SELECT plays, last_played, score FROM track_affinity WHERE track_id = ?`, id).
		Scan(&t.Plays, &last, &t.Affinity); err != nil {
		return nil, err
	}
	t.LastPlayed = last.String
	if t.Tags, t.Notes, err = SubjectJudgments(ctx, q, "track", id); err != nil {
		return nil, err
	}
	lrows, err := q.QueryContext(ctx, `SELECT tag, count FROM track_tags WHERE track_id = ? ORDER BY rank`, id)
	if err != nil {
		return nil, err
	}
	t.LastfmTags = []TagCount{}
	for lrows.Next() {
		var tc TagCount
		if err := lrows.Scan(&tc.Name, &tc.Count); err != nil {
			lrows.Close()
			return nil, err
		}
		t.LastfmTags = append(t.LastfmTags, tc)
	}
	lrows.Close()
	if err := lrows.Err(); err != nil {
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
	ID         string     `json:"id"`
	URI        string     `json:"uri"`
	Name       string     `json:"name"`
	Genres     []string   `json:"genres"`
	LastfmTags []TagCount `json:"lastfm_tags"`
	// Tags and Notes are judgments recorded with spindle tag and note.
	Tags        []CurrentTag `json:"tags"`
	Notes       []Note       `json:"notes"`
	Followed    bool         `json:"followed"`
	FetchedAt   string       `json:"fetched_at,omitempty"`
	SavedTracks int          `json:"saved_tracks"`
	SavedAlbums int          `json:"saved_albums"`
	Tracks      List[Ref]    `json:"tracks"`
}

// GetArtist returns an artist with up to limit of their tracks in the
// library (saved first, then by name; limit <= 0 for all).
func GetArtist(ctx context.Context, q Querier, id string, limit int, hint string) (*ArtistDetail, error) {
	var a ArtistDetail
	var genres string
	var fetched sql.NullString
	var followed, trackCount int
	err := q.QueryRowContext(ctx, `SELECT a.id, a.name, a.genres, a.fetched_at,
			EXISTS (SELECT 1 FROM followed_artists f WHERE f.artist_id = a.id),
			(SELECT count(*) FROM saved_tracks s JOIN track_artists ta ON ta.track_id = s.track_id WHERE ta.artist_id = a.id),
			(SELECT count(*) FROM saved_albums s JOIN album_artists aa ON aa.album_id = s.album_id WHERE aa.artist_id = a.id),
			(SELECT count(DISTINCT ta.track_id) FROM track_artists ta WHERE ta.artist_id = a.id)
		FROM artists a WHERE a.id = ?`, id).Scan(&a.ID, &a.Name, &genres, &fetched, &followed, &a.SavedTracks, &a.SavedAlbums, &trackCount)
	if err != nil {
		return nil, err
	}
	a.URI = "spotify:artist:" + a.ID
	a.FetchedAt, a.Followed = fetched.String, followed == 1
	a.Genres = []string{}
	if err := json.Unmarshal([]byte(genres), &a.Genres); err != nil {
		return nil, err
	}
	tags, err := ArtistTags(ctx, q, []string{Fold(a.Name)})
	if err != nil {
		return nil, err
	}
	a.LastfmTags = tags[Fold(a.Name)]
	if a.LastfmTags == nil {
		a.LastfmTags = []TagCount{}
	}
	if a.Tags, a.Notes, err = SubjectJudgments(ctx, q, "artist", a.ID); err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = -1
	}
	tracks, err := refs(q.QueryContext(ctx, `SELECT DISTINCT t.id, t.name FROM track_artists ta
		JOIN tracks t ON t.id = ta.track_id
		LEFT JOIN saved_tracks s ON s.track_id = t.id
		WHERE ta.artist_id = ? ORDER BY s.added_at IS NULL, s.added_at DESC, t.name LIMIT ?`, id, limit))
	a.Tracks = NewList(tracks, trackCount, hint)
	return &a, err
}

type PlaylistEntry struct {
	Position    int    `json:"position"`
	URI         string `json:"uri"`
	TrackID     string `json:"track_id,omitempty"`
	Name        string `json:"name"`
	ArtistNames string `json:"artist_names"`
	AddedAt     string `json:"added_at,omitempty"`
}

type PlaylistDetail struct {
	ID               string              `json:"id"`
	URI              string              `json:"uri"`
	Name             string              `json:"name"`
	Description      string              `json:"description"`
	OwnerID          string              `json:"owner_id"`
	Public           *bool               `json:"public"`
	Collaborative    bool                `json:"collaborative"`
	Managed          bool                `json:"managed"`
	CreatedBySpindle bool                `json:"created_by_spindle"`
	SnapshotID       string              `json:"snapshot_id"`
	Snapshots        int                 `json:"snapshots"`
	FetchedAt        string              `json:"fetched_at,omitempty"`
	RemovedAt        string              `json:"removed_at,omitempty"`
	Tags             []CurrentTag        `json:"tags"`
	Notes            []Note              `json:"notes"`
	Tracks           List[PlaylistEntry] `json:"tracks"`
}

// GetPlaylist returns a playlist and its first limit current items
// (limit <= 0 returns all).
func GetPlaylist(ctx context.Context, q Querier, id string, limit int, hint string) (*PlaylistDetail, error) {
	var p PlaylistDetail
	var public sql.NullInt64
	var snap, fetched, removed sql.NullString
	var collab, managed, created, total int
	err := q.QueryRowContext(ctx, `SELECT id, name, description, owner_id, public, collaborative, managed, created_by_spindle,
			snapshot_id, fetched_at, removed_at,
			(SELECT count(*) FROM playlist_snapshots s WHERE s.playlist_id = p.id),
			(SELECT count(*) FROM playlist_items i WHERE i.playlist_id = p.id AND i.snapshot_id = p.snapshot_id)
		FROM playlists p WHERE id = ?`, id).Scan(&p.ID, &p.Name, &p.Description, &p.OwnerID, &public, &collab, &managed, &created,
		&snap, &fetched, &removed, &p.Snapshots, &total)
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
	if p.Tags, p.Notes, err = SubjectJudgments(ctx, q, "playlist", p.ID); err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = -1
	}
	rows, err := q.QueryContext(ctx, `SELECT pi.position, coalesce(pi.uri, ''), pi.track_id, coalesce(t.name, pi.name, ''),
			coalesce(`+TrackArtistsSQL("pi.track_id")+`, ''), pi.added_at
		FROM playlist_items pi
		LEFT JOIN tracks t ON t.id = pi.track_id
		WHERE pi.playlist_id = ? AND pi.snapshot_id = ?
		ORDER BY pi.position LIMIT ?`, id, p.SnapshotID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var entries []PlaylistEntry
	for rows.Next() {
		var e PlaylistEntry
		var trackID, added sql.NullString
		if err := rows.Scan(&e.Position, &e.URI, &trackID, &e.Name, &e.ArtistNames, &added); err != nil {
			return nil, err
		}
		e.TrackID, e.AddedAt = trackID.String, added.String
		entries = append(entries, e)
	}
	p.Tracks = NewList(entries, total, hint)
	return &p, rows.Err()
}

type AlbumDetail struct {
	ID          string `json:"id"`
	URI         string `json:"uri"`
	Name        string `json:"name"`
	Artists     []Ref  `json:"artists"`
	AlbumType   string `json:"album_type"`
	ReleaseDate string `json:"release_date"`
	TotalTracks int    `json:"total_tracks"`
	SavedAt     string `json:"saved_at"`
	// Tracks are the album's tracks stored locally (liked, in playlists or
	// played), by disc and track number.
	Tracks List[Ref] `json:"tracks"`
	// Tags and Notes are judgments recorded with spindle tag and note.
	Tags  []CurrentTag `json:"tags"`
	Notes []Note       `json:"notes"`
}

// GetAlbum returns an album with its first limit stored tracks (limit <= 0
// returns all).
func GetAlbum(ctx context.Context, q Querier, id string, limit int, hint string) (*AlbumDetail, error) {
	var al AlbumDetail
	var typ, release, saved sql.NullString
	var total sql.NullInt64
	err := q.QueryRowContext(ctx, `SELECT al.id, al.name, al.album_type, al.release_date, al.total_tracks, s.added_at
		FROM albums al LEFT JOIN saved_albums s ON s.album_id = al.id WHERE al.id = ?`, id).
		Scan(&al.ID, &al.Name, &typ, &release, &total, &saved)
	if err != nil {
		return nil, err
	}
	al.URI = "spotify:album:" + al.ID
	al.AlbumType, al.ReleaseDate, al.TotalTracks, al.SavedAt = typ.String, release.String, int(total.Int64), saved.String
	if al.Artists, err = refs(q.QueryContext(ctx, `SELECT a.id, a.name FROM album_artists x JOIN artists a ON a.id = x.artist_id
		WHERE x.album_id = ? ORDER BY x.position`, id)); err != nil {
		return nil, err
	}
	var count int
	if err := q.QueryRowContext(ctx, `SELECT count(*) FROM tracks WHERE album_id = ?`, id).Scan(&count); err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = -1
	}
	tracks, err := refs(q.QueryContext(ctx, `SELECT id, name FROM tracks WHERE album_id = ? ORDER BY disc_number, track_number, name LIMIT ?`, id, limit))
	if err != nil {
		return nil, err
	}
	al.Tracks = NewList(tracks, count, hint)
	if al.Tags, al.Notes, err = SubjectJudgments(ctx, q, "album", id); err != nil {
		return nil, err
	}
	return &al, nil
}
