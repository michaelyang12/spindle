package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"

	"github.com/michaelyang12/spindle/internal/contract"
)

// Readers for the show commands (schemas/out/show.*.v2.json). Each pages
// its main list with limit (0 for no cap) and offset; tags and notes are
// always complete.

// ShowTrack reads one stored track with its library context, plays,
// affinity, judgments and a page of its playlist entries.
func ShowTrack(ctx context.Context, q Querier, id string, limit, offset int) (*contract.TrackDetail, error) {
	ref, err := TrackEntity(ctx, q, id)
	if err != nil {
		return nil, err
	}
	d := contract.TrackDetail{TrackRef: ref.TrackRef}
	var release, isrc, saved, last sql.NullString
	err = q.QueryRowContext(ctx, `SELECT al.release_date, t.explicit, t.isrc, s.added_at, coalesce(f.plays, 0), f.last_played
		FROM tracks t
		LEFT JOIN albums al ON al.id = t.album_id
		LEFT JOIN saved_tracks s ON s.track_id = t.id
		LEFT JOIN track_affinity f ON f.track_id = t.id
		WHERE t.id = ?`, id).Scan(&release, &d.Explicit, &isrc, &saved, &d.PlayCount, &last)
	if err != nil {
		return nil, err
	}
	d.Release = contract.ReleaseOf(release.String)
	d.ISRC = nonEmpty(isrc)
	d.SavedAt = contract.StoredTimeOrNull(saved.String)
	d.LastPlayedAt = contract.StoredTimeOrNull(last.String)
	aff, err := AffinityOf(ctx, q, id)
	if err != nil {
		return nil, err
	}
	d.Affinity = contract.Affinity{Max: contract.AffinityMax}
	if aff != nil {
		d.Affinity = *aff
	}
	if d.Tags, d.Notes, err = subjectJudgmentEntries(ctx, q, "track", id); err != nil {
		return nil, err
	}
	pls, err := trackPlaylists(ctx, q, id)
	if err != nil {
		return nil, err
	}
	d.Playlists = contract.Page(pls, limit, offset, contract.TrackPlaylistsOrder)
	return &d, nil
}

// trackPlaylists lists every entry of a track in playlists still in the
// library, by playlist name key, playlist ID, then position.
func trackPlaylists(ctx context.Context, q Querier, trackID string) ([]contract.PlaylistPosition, error) {
	rows, err := q.QueryContext(ctx, `SELECT p.id, p.name, p.managed, p.total, p.public, pi.position
		FROM playlist_items pi JOIN playlists p ON p.id = pi.playlist_id
		WHERE pi.track_id = ? AND p.removed_at IS NULL
		ORDER BY fold(p.name), p.id, pi.position`, trackID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []contract.PlaylistPosition{}
	for rows.Next() {
		var pp contract.PlaylistPosition
		p := &pp.Playlist
		var public sql.NullBool
		if err := rows.Scan(&p.ID, &p.Name, &p.Managed, &p.TrackCount, &public, &pp.Position); err != nil {
			return nil, err
		}
		p.Type, p.URI = "playlist", "spotify:playlist:"+p.ID
		if public.Valid {
			b := public.Bool
			p.Public = &b
		}
		out = append(out, pp)
	}
	return out, rows.Err()
}

// ShowArtist reads one stored artist with its library counts, judgments
// and a page of the stored tracks crediting it.
func ShowArtist(ctx context.Context, q Querier, id string, limit, offset int) (*contract.ArtistDetail, error) {
	var (
		d       contract.ArtistDetail
		name    string
		genres  string
		fetched sql.NullString
	)
	err := q.QueryRowContext(ctx, `SELECT a.name, coalesce(a.genres, '[]'), a.fetched_at,
			EXISTS (SELECT 1 FROM followed_artists f WHERE f.artist_id = a.id),
			(SELECT count(DISTINCT s.track_id) FROM saved_tracks s JOIN track_artists ta ON ta.track_id = s.track_id WHERE ta.artist_id = a.id),
			(SELECT count(DISTINCT s.album_id) FROM saved_albums s JOIN album_artists aa ON aa.album_id = s.album_id WHERE aa.artist_id = a.id)
		FROM artists a WHERE a.id = ?`, id).Scan(&name, &genres, &fetched, &d.Followed, &d.SavedTrackCount, &d.SavedAlbumCount)
	if err != nil {
		return nil, err
	}
	d.ArtistRef = contract.NewArtistRef(id, name)
	d.FetchedAt = contract.StoredTimeOrNull(fetched.String)
	d.Genres = []string{}
	if err := json.Unmarshal([]byte(genres), &d.Genres); err != nil {
		return nil, err
	}
	if d.Genres == nil {
		d.Genres = []string{}
	}
	if d.Tags, d.Notes, err = subjectJudgmentEntries(ctx, q, "artist", id); err != nil {
		return nil, err
	}
	type row struct {
		id    string
		saved sql.NullString
	}
	rows, err := q.QueryContext(ctx, `SELECT t.id, s.added_at FROM tracks t
		LEFT JOIN saved_tracks s ON s.track_id = t.id
		WHERE t.id IN (SELECT track_id FROM track_artists WHERE artist_id = ?)
		ORDER BY s.added_at IS NULL, s.added_at DESC, fold(t.name), t.id`, id)
	all, err := scanRows(rows, err, func(rows *sql.Rows) (row, error) {
		var r row
		err := rows.Scan(&r.id, &r.saved)
		return r, err
	})
	if err != nil {
		return nil, err
	}
	page := contract.Page(all, limit, offset, contract.ArtistTracksOrder)
	items := make([]contract.ArtistTrack, len(page.Items))
	for i, r := range page.Items {
		t, err := TrackEntity(ctx, q, r.id)
		if err != nil {
			return nil, err
		}
		items[i] = contract.ArtistTrack{Track: t.TrackRef, SavedAt: contract.StoredTimeOrNull(r.saved.String)}
	}
	d.Tracks = contract.NewList(items, page.Total, limit, offset, contract.ArtistTracksOrder)
	return &d, nil
}

// albumTypes are the album types the contract names; others read as null.
var albumTypes = map[string]bool{"album": true, "single": true, "compilation": true}

// ShowAlbum reads one stored album with its release, saved date,
// judgments and a page of its stored tracks.
func ShowAlbum(ctx context.Context, q Querier, id string, limit, offset int) (*contract.AlbumDetail, error) {
	ref, err := AlbumEntity(ctx, q, id)
	if err != nil {
		return nil, err
	}
	d := contract.AlbumDetail{AlbumRef: ref.AlbumRef}
	var typ, release, saved sql.NullString
	var total sql.NullInt64
	err = q.QueryRowContext(ctx, `SELECT al.album_type, al.release_date, al.total_tracks, s.added_at
		FROM albums al LEFT JOIN saved_albums s ON s.album_id = al.id WHERE al.id = ?`, id).Scan(&typ, &release, &total, &saved)
	if err != nil {
		return nil, err
	}
	if t := strings.ToLower(typ.String); albumTypes[t] {
		d.AlbumType = &t
	}
	d.Release = contract.ReleaseOf(release.String)
	if total.Valid && total.Int64 >= 0 {
		n := int(total.Int64)
		d.TotalTrackCount = &n
	}
	d.SavedAt = contract.StoredTimeOrNull(saved.String)
	if d.Tags, d.Notes, err = subjectJudgmentEntries(ctx, q, "album", id); err != nil {
		return nil, err
	}
	type row struct {
		id            string
		disc, trackNo sql.NullInt64
	}
	rows, err := q.QueryContext(ctx, `SELECT id, disc_number, track_number FROM tracks WHERE album_id = ?
		ORDER BY disc_number, track_number, fold(name), id`, id)
	all, err := scanRows(rows, err, func(rows *sql.Rows) (row, error) {
		var r row
		err := rows.Scan(&r.id, &r.disc, &r.trackNo)
		return r, err
	})
	if err != nil {
		return nil, err
	}
	page := contract.Page(all, limit, offset, contract.AlbumTracksOrder)
	items := make([]contract.AlbumTrack, len(page.Items))
	for i, r := range page.Items {
		t, err := TrackEntity(ctx, q, r.id)
		if err != nil {
			return nil, err
		}
		items[i] = contract.AlbumTrack{DiscNumber: positive(r.disc), TrackNumber: positive(r.trackNo), Track: t.TrackRef}
	}
	d.Tracks = contract.NewList(items, page.Total, limit, offset, contract.AlbumTracksOrder)
	return &d, nil
}

// ShowPlaylist reads one stored playlist with its metadata, judgments and
// a page of its stored entries.
func ShowPlaylist(ctx context.Context, q Querier, id string, limit, offset int) (*contract.PlaylistDetail, error) {
	ref, err := PlaylistRefOf(ctx, q, id)
	if err != nil {
		return nil, err
	}
	d := contract.PlaylistDetail{PlaylistRef: ref}
	var desc string
	var snap, fetched, removed sql.NullString
	err = q.QueryRowContext(ctx, `SELECT description, owner_id, collaborative, created_by_spindle, snapshot_id, fetched_at, removed_at
		FROM playlists WHERE id = ?`, id).Scan(&desc, &d.OwnerID, &d.Collaborative, &d.CreatedBySpindle, &snap, &fetched, &removed)
	if err != nil {
		return nil, err
	}
	d.Description = &desc
	d.SnapshotID = nonEmpty(snap)
	// The stored entries are as of the last read that found this snapshot.
	if d.SnapshotID != nil {
		d.FetchedAt = contract.StoredTimeOrNull(fetched.String)
	}
	d.RemovedAt = contract.StoredTimeOrNull(removed.String)
	if d.Tags, d.Notes, err = subjectJudgmentEntries(ctx, q, "playlist", id); err != nil {
		return nil, err
	}
	entries, total, err := PlaylistEntries(ctx, q, id, limit, offset)
	if err != nil {
		return nil, err
	}
	d.Entries = contract.NewList(entries, total, limit, offset, contract.PlaylistEntryOrder)
	return &d, nil
}

// subjectJudgmentEntries are a subject's current tags and its notes as a
// complete List.
func subjectJudgmentEntries(ctx context.Context, q Querier, typ, id string) ([]contract.TagEntry, contract.List[contract.NoteEntry], error) {
	tags, err := TagEntries(ctx, q, typ, id)
	if err != nil {
		return nil, contract.List[contract.NoteEntry]{}, err
	}
	notes, err := NoteEntries(ctx, q, typ, id)
	return tags, contract.Complete(notes, contract.NotesOrder), err
}

// scanRows reads every row with scan.
func scanRows[T any](rows *sql.Rows, err error, scan func(*sql.Rows) (T, error)) ([]T, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []T
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// nonEmpty is a stored string, or nil when it is NULL or "".
func nonEmpty(s sql.NullString) *string {
	if !s.Valid || s.String == "" {
		return nil
	}
	v := s.String
	return &v
}

// positive is a stored 1-based number, or nil when it is NULL or not
// positive.
func positive(n sql.NullInt64) *int {
	if !n.Valid || n.Int64 < 1 {
		return nil
	}
	v := int(n.Int64)
	return &v
}
