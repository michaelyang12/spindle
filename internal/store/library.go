package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/michaelyang12/spindle/internal/spotify"
)

func scanStrings(rows *sql.Rows) ([]string, error) {
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// SavedKind names one of the saved-item tables.
type SavedKind struct {
	Table  string
	Column string
}

var (
	SavedTracksKind = SavedKind{Table: "saved_tracks", Column: "track_id"}
	SavedAlbumsKind = SavedKind{Table: "saved_albums", Column: "album_id"}
)

func (db *DB) CountSaved(ctx context.Context, k SavedKind) (int, error) {
	var n int
	err := db.QueryRowContext(ctx, `SELECT count(*) FROM `+k.Table).Scan(&n)
	return n, err
}

// HasSaved reports whether id is saved with exactly this added_at.
func (db *DB) HasSaved(ctx context.Context, k SavedKind, id, addedAt string) (bool, error) {
	var x int
	err := db.QueryRowContext(ctx, `SELECT 1 FROM `+k.Table+` WHERE `+k.Column+` = ? AND added_at = ?`, id, addedAt).Scan(&x)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

func (db *DB) SavedIDs(ctx context.Context, k SavedKind) ([]string, error) {
	rows, err := db.QueryContext(ctx, `SELECT `+k.Column+` FROM `+k.Table)
	if err != nil {
		return nil, err
	}
	return scanStrings(rows)
}

func SetSaved(ctx context.Context, q execer, k SavedKind, id, addedAt string) error {
	_, err := q.ExecContext(ctx, `INSERT INTO `+k.Table+` (`+k.Column+`, added_at) VALUES (?, ?)
		ON CONFLICT (`+k.Column+`) DO UPDATE SET added_at = excluded.added_at`, id, addedAt)
	return err
}

func DeleteSaved(ctx context.Context, q execer, k SavedKind, ids []string) error {
	for _, id := range ids {
		if _, err := q.ExecContext(ctx, `DELETE FROM `+k.Table+` WHERE `+k.Column+` = ?`, id); err != nil {
			return err
		}
	}
	return nil
}

func SetFollowed(ctx context.Context, q execer, artistID string) error {
	_, err := q.ExecContext(ctx, `INSERT INTO followed_artists (artist_id, first_seen_at) VALUES (?, ?)
		ON CONFLICT (artist_id) DO NOTHING`, artistID, Now())
	return err
}

func (db *DB) FollowedIDs(ctx context.Context) ([]string, error) {
	rows, err := db.QueryContext(ctx, `SELECT artist_id FROM followed_artists`)
	if err != nil {
		return nil, err
	}
	return scanStrings(rows)
}

func DeleteFollowed(ctx context.Context, q execer, ids []string) error {
	for _, id := range ids {
		if _, err := q.ExecContext(ctx, `DELETE FROM followed_artists WHERE artist_id = ?`, id); err != nil {
			return err
		}
	}
	return nil
}

// UpsertPlaylist stores metadata of a playlist in the user's library (listed
// by Spotify, or just created), without touching snapshot_id, which only
// moves once that snapshot's items are stored. It clears removed_at.
func UpsertPlaylist(ctx context.Context, q execer, p *spotify.Playlist) error {
	return upsertPlaylist(ctx, q, p, true)
}

// RefreshPlaylistMeta stores metadata read for one playlist by ID. Such a
// read works for playlists removed from the library too (Spotify only
// unfollows them), so it leaves removed_at as it is.
func RefreshPlaylistMeta(ctx context.Context, q execer, p *spotify.Playlist) error {
	return upsertPlaylist(ctx, q, p, false)
}

func upsertPlaylist(ctx context.Context, q execer, p *spotify.Playlist, listed bool) error {
	var public any
	if p.Public != nil {
		public = boolInt(*p.Public)
	}
	removed := "removed_at"
	if listed {
		removed = "NULL"
	}
	_, err := q.ExecContext(ctx, `INSERT INTO playlists (id, name, description, owner_id, public, collaborative, total, raw, fetched_at, removed_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, NULL)
		ON CONFLICT (id) DO UPDATE SET
			name = excluded.name, description = excluded.description, owner_id = excluded.owner_id,
			public = excluded.public, collaborative = excluded.collaborative, total = excluded.total,
			raw = excluded.raw, fetched_at = excluded.fetched_at, removed_at = `+removed,
		p.ID, p.Name, p.Description, p.Owner.ID, public, boolInt(p.Collaborative), p.Total(), playlistRaw(p), Now())
	return err
}

// SetPlaylistRemoved records that a plan removed a playlist from the user's
// library (removed) or added it back. The row and its items stay either way.
func SetPlaylistRemoved(ctx context.Context, q execer, id string, removed bool) error {
	var at any
	if removed {
		at = Now()
	}
	_, err := q.ExecContext(ctx, `UPDATE playlists SET removed_at = ? WHERE id = ?`, at, id)
	return err
}

// StoredSnapshot is the snapshot a playlist's current items were stored for.
func (db *DB) StoredSnapshot(ctx context.Context, playlistID string) (string, error) {
	var s sql.NullString
	err := db.QueryRowContext(ctx, `SELECT snapshot_id FROM playlists WHERE id = ?`, playlistID).Scan(&s)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return s.String, err
}

// SaveItems replaces a playlist's stored items with the complete list Spotify
// returned for snapshotID, and records that snapshot as the current one.
// Only the current contents are kept; undo works from plan_log.
func SaveItems(ctx context.Context, q execer, playlistID, snapshotID string, items []spotify.PlaylistItem) error {
	if snapshotID == "" {
		return fmt.Errorf("playlist %s: empty snapshot id", playlistID)
	}
	if _, err := q.ExecContext(ctx, `DELETE FROM playlist_items WHERE playlist_id = ?`, playlistID); err != nil {
		return err
	}
	for i := range items {
		it := &items[i]
		entry := it.Entry()
		var uri, trackID, name any
		if entry != nil {
			uri, name = nullString(entry.URI), nullString(entry.Name)
			if entry.IsCatalogTrack() {
				if err := UpsertTrack(ctx, q, entry); err != nil {
					return err
				}
				trackID = entry.ID
			}
		}
		var addedAt, addedBy any
		if it.AddedAt != nil && *it.AddedAt != "" {
			addedAt = *it.AddedAt
		}
		if it.AddedBy != nil && it.AddedBy.ID != "" {
			addedBy = it.AddedBy.ID
		}
		isLocal := it.IsLocal || (entry != nil && entry.IsLocal)
		if _, err := q.ExecContext(ctx, `INSERT INTO playlist_items (playlist_id, position, uri, track_id, name, added_at, added_by, is_local)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, playlistID, i, uri, trackID, name, addedAt, addedBy, boolInt(isLocal)); err != nil {
			return err
		}
	}
	_, err := q.ExecContext(ctx, `UPDATE playlists SET snapshot_id = ? WHERE id = ?`, snapshotID, playlistID)
	return err
}

// ListedPlaylistPages estimates how many pages of pageSize the user's
// playlist list takes: the playlists the last sync listed (owned ones in
// the library; followed ones are not stored), plus one page for those.
func (db *DB) ListedPlaylistPages(ctx context.Context, pageSize int) (int, error) {
	var n int
	err := db.QueryRowContext(ctx, `SELECT count(*) FROM playlists WHERE removed_at IS NULL`).Scan(&n)
	return n/pageSize + 2, err
}

// MarkPlaylistsRemoved flags stored playlists that are no longer in the
// user's library. Their rows and last stored items are kept, so tags and
// notes on them still resolve.
func MarkPlaylistsRemoved(ctx context.Context, q execer, keep []string) (int, error) {
	args := make([]any, len(keep)+1)
	args[0] = Now()
	marks := make([]string, len(keep))
	for i, id := range keep {
		args[i+1] = id
		marks[i] = "?"
	}
	where := "removed_at IS NULL"
	if len(keep) > 0 {
		where += " AND id NOT IN (" + strings.Join(marks, ",") + ")"
	}
	res, err := q.ExecContext(ctx, `UPDATE playlists SET removed_at = ? WHERE `+where, args...)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	return int(n), err
}
