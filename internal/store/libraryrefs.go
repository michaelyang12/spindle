package store

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"strings"

	"github.com/michaelyang12/spindle/internal/contract"
)

// affinitySQL selects a track's affinity score and its weighted components
// from track_affinity a and affinity_weights w.
const affinitySQL = `a.score,
	w.saved * a.saved,
	w.per_playlist * min(a.playlists, w.playlist_cap),
	w.saved_album * a.album_saved,
	w.followed_artist * a.artist_followed,
	w.top_short * coalesce((51 - a.short_rank) / 50.0, 0),
	w.top_medium * coalesce((51 - a.medium_rank) / 50.0, 0),
	w.top_long * coalesce((51 - a.long_rank) / 50.0, 0),
	w.per_play * min(a.decayed_plays, w.play_cap)`

// AffinityOf is a track's affinity with its components, or nil when the
// track is not stored.
func AffinityOf(ctx context.Context, q Querier, trackID string) (*contract.Affinity, error) {
	var a contract.Affinity
	c := &a.Components
	err := q.QueryRowContext(ctx, `SELECT `+affinitySQL+` FROM track_affinity a CROSS JOIN affinity_weights w WHERE a.track_id = ?`, trackID).
		Scan(&a.Score, &c.Saved, &c.Playlists, &c.SavedAlbum, &c.FollowedArtist, &c.TopShort, &c.TopMedium, &c.TopLong, &c.Plays)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	a.Max = contract.AffinityMax
	for _, v := range []*float64{&c.Saved, &c.Playlists, &c.SavedAlbum, &c.FollowedArtist, &c.TopShort, &c.TopMedium, &c.TopLong, &c.Plays} {
		*v = math.Round(*v*1000) / 1000
	}
	return &a, nil
}

// TagEntries are the tags a subject carries, in kind order (mood, energy,
// context, genre), then by name.
func TagEntries(ctx context.Context, q Querier, typ, id string) ([]contract.TagEntry, error) {
	rows, err := q.QueryContext(ctx, `SELECT c.tag, c.kind, c.tagged_at, coalesce(c.reason, ''), c.judgment_id
		FROM current_tags c JOIN tag_vocab v ON v.name = c.tag
		WHERE c.subject_type = ? AND c.subject_id = ? ORDER BY `+kindOrder+`, c.tag`, typ, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []contract.TagEntry{}
	for rows.Next() {
		var e contract.TagEntry
		if err := rows.Scan(&e.Tag, &e.Kind, &e.TaggedAt, &e.Reason, &e.JudgmentID); err != nil {
			return nil, err
		}
		e.TaggedAt = contract.StoredTime(e.TaggedAt)
		out = append(out, e)
	}
	return out, rows.Err()
}

// NoteEntries are a subject's notes, newest first.
func NoteEntries(ctx context.Context, q Querier, typ, id string) ([]contract.NoteEntry, error) {
	rows, err := q.QueryContext(ctx, `SELECT id, note, created_at FROM judgments
		WHERE subject_type = ? AND subject_id = ? AND op = 'note' ORDER BY id DESC`, typ, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []contract.NoteEntry{}
	for rows.Next() {
		var n contract.NoteEntry
		if err := rows.Scan(&n.JudgmentID, &n.Text, &n.CreatedAt); err != nil {
			return nil, err
		}
		n.CreatedAt = contract.StoredTime(n.CreatedAt)
		out = append(out, n)
	}
	return out, rows.Err()
}

// PlaylistEntries are one page of a playlist's stored entries in position
// order, every kind included (track, episode, local, unavailable), with
// the number of entries before paging. limit 0 means no cap.
func PlaylistEntries(ctx context.Context, q Querier, playlistID string, limit, offset int) ([]contract.PlaylistEntry, int, error) {
	var total int
	if err := q.QueryRowContext(ctx, `SELECT count(*) FROM playlist_items WHERE playlist_id = ?`, playlistID).Scan(&total); err != nil {
		return nil, 0, err
	}
	out, err := playlistEntries(ctx, q, `SELECT position, uri, track_id, name, added_at, is_local
		FROM playlist_items WHERE playlist_id = ? ORDER BY position LIMIT ? OFFSET ?`, playlistID, Paging{limit, offset}.sqlLimit(), offset)
	return out, total, err
}

// PlaylistEntriesAt are a playlist's stored entries at the given
// positions, in position order.
func PlaylistEntriesAt(ctx context.Context, q Querier, playlistID string, positions []int) ([]contract.PlaylistEntry, error) {
	if len(positions) == 0 {
		return []contract.PlaylistEntry{}, nil
	}
	args := make([]any, 0, len(positions)+1)
	args = append(args, playlistID)
	for _, p := range positions {
		args = append(args, p)
	}
	marks := strings.Repeat(",?", len(positions))[1:]
	return playlistEntries(ctx, q, `SELECT position, uri, track_id, name, added_at, is_local
		FROM playlist_items WHERE playlist_id = ? AND position IN (`+marks+`) ORDER BY position`, args...)
}

// playlistEntries builds the entries a query of (position, uri, track_id,
// name, added_at, is_local) selects.
func playlistEntries(ctx context.Context, q Querier, query string, args ...any) ([]contract.PlaylistEntry, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	type row struct {
		pos                     int
		uri, track, name, added sql.NullString
		local                   bool
	}
	var all []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.pos, &r.uri, &r.track, &r.name, &r.added, &r.local); err != nil {
			rows.Close()
			return nil, err
		}
		all = append(all, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]contract.PlaylistEntry, 0, len(all))
	for _, r := range all {
		e := contract.PlaylistEntry{Position: r.pos, Kind: "unavailable"}
		switch {
		case !r.uri.Valid:
		case r.local || strings.HasPrefix(r.uri.String, "spotify:local:"):
			e.Kind = "local"
		case strings.HasPrefix(r.uri.String, "spotify:episode:"):
			e.Kind = "episode"
		case r.track.Valid:
			t, err := TrackEntity(ctx, q, r.track.String)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return nil, err
			}
			if err == nil {
				e.Kind, e.Track = "track", &t.TrackRef
				e.Name = &t.Name
			}
		}
		if e.Kind != "unavailable" {
			e.URI = &r.uri.String
			if e.Name == nil {
				name := r.name.String
				e.Name = &name
			}
		}
		if r.added.Valid && r.added.String != "" {
			at := contract.StoredTime(r.added.String)
			e.AddedAt = &at
		}
		out = append(out, e)
	}
	return out, nil
}
