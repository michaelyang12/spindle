package store

import (
	"context"
	"encoding/json"
	"time"

	"github.com/michaelyang12/spindle/internal/spotify"
)

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func nullString(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// UpsertArtistName records an artist seen only as a simplified object.
func UpsertArtistName(ctx context.Context, q execer, a spotify.SimpleArtist) error {
	if a.ID == "" {
		return nil
	}
	_, err := q.ExecContext(ctx, `INSERT INTO artists (id, name, name_key) VALUES (?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET name = excluded.name, name_key = excluded.name_key`, a.ID, a.Name, Fold(a.Name))
	return err
}

// UpsertArtist stores a full artist object, marking it as fetched.
func UpsertArtist(ctx context.Context, q execer, a *spotify.Artist) error {
	genres := a.Genres
	if genres == nil {
		genres = []string{}
	}
	g, err := json.Marshal(genres)
	if err != nil {
		return err
	}
	_, err = q.ExecContext(ctx, `INSERT INTO artists (id, name, name_key, genres, raw, fetched_at) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET name = excluded.name, name_key = excluded.name_key, genres = excluded.genres,
			raw = excluded.raw, fetched_at = excluded.fetched_at`,
		a.ID, a.Name, Fold(a.Name), string(g), string(a.Raw), Now())
	return err
}

// MarkArtistMissing stops an artist Spotify no longer knows from being looked up again.
func MarkArtistMissing(ctx context.Context, q execer, id string) error {
	_, err := q.ExecContext(ctx, `UPDATE artists SET fetched_at = ? WHERE id = ?`, Now(), id)
	return err
}

// UpsertAlbum stores an album. A simplified album never overwrites the raw
// JSON of a full one.
func UpsertAlbum(ctx context.Context, q execer, a *spotify.Album) error {
	if a.ID == "" {
		return nil
	}
	for _, ar := range a.Artists {
		if err := UpsertArtistName(ctx, q, ar); err != nil {
			return err
		}
	}
	full := boolInt(a.Full())
	_, err := q.ExecContext(ctx, `INSERT INTO albums (id, name, album_type, release_date, total_tracks, is_full, raw, fetched_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET
			name = excluded.name, album_type = excluded.album_type, release_date = excluded.release_date,
			total_tracks = excluded.total_tracks,
			raw = CASE WHEN excluded.is_full >= albums.is_full THEN excluded.raw ELSE albums.raw END,
			is_full = max(albums.is_full, excluded.is_full),
			fetched_at = excluded.fetched_at`,
		a.ID, a.Name, nullString(a.AlbumType), nullString(a.ReleaseDate), a.TotalTracks, full, string(a.Raw), Now())
	if err != nil {
		return err
	}
	if len(a.Artists) == 0 {
		return nil
	}
	if _, err := q.ExecContext(ctx, `DELETE FROM album_artists WHERE album_id = ?`, a.ID); err != nil {
		return err
	}
	for i, ar := range a.Artists {
		if ar.ID == "" {
			continue
		}
		if _, err := q.ExecContext(ctx, `INSERT INTO album_artists (album_id, position, artist_id) VALUES (?, ?, ?)`, a.ID, i, ar.ID); err != nil {
			return err
		}
	}
	return nil
}

// UpsertTrack stores a catalog track with its album and artists. Episodes and
// local files are ignored (callers should check IsCatalogTrack).
func UpsertTrack(ctx context.Context, q execer, t *spotify.Track) error {
	if !t.IsCatalogTrack() {
		return nil
	}
	if err := UpsertAlbum(ctx, q, &t.Album); err != nil {
		return err
	}
	for _, ar := range t.Artists {
		if err := UpsertArtistName(ctx, q, ar); err != nil {
			return err
		}
	}
	_, err := q.ExecContext(ctx, `INSERT INTO tracks (id, name, name_key, album_id, duration_ms, explicit, isrc, disc_number, track_number, raw, fetched_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET
			name = excluded.name, name_key = excluded.name_key, album_id = excluded.album_id, duration_ms = excluded.duration_ms,
			explicit = excluded.explicit, isrc = coalesce(excluded.isrc, tracks.isrc),
			disc_number = excluded.disc_number, track_number = excluded.track_number,
			raw = excluded.raw, fetched_at = excluded.fetched_at`,
		t.ID, t.Name, Fold(t.Name), nullString(t.Album.ID), t.DurationMS, boolInt(t.Explicit), nullString(t.ExternalIDs.ISRC),
		t.DiscNumber, t.TrackNumber, string(t.Raw), Now())
	if err != nil {
		return err
	}
	if _, err := q.ExecContext(ctx, `DELETE FROM track_artists WHERE track_id = ?`, t.ID); err != nil {
		return err
	}
	for i, ar := range t.Artists {
		if ar.ID == "" {
			continue
		}
		if _, err := q.ExecContext(ctx, `INSERT INTO track_artists (track_id, position, artist_id) VALUES (?, ?, ?)`, t.ID, i, ar.ID); err != nil {
			return err
		}
	}
	return nil
}

// MarkLookupFailed sends an artist whose lookup failed to the back of the queue.
func MarkLookupFailed(ctx context.Context, q execer, id string) error {
	_, err := q.ExecContext(ctx, `UPDATE artists SET lookup_failed_at = ? WHERE id = ?`, Now(), id)
	return err
}

// ArtistsToFetch returns artists never looked up individually: never-failed
// ones first, those on the most tracks first, then earlier failures.
// ArtistsToFetch returns artists still lacking a full object, most-credited
// first. An artist whose lookup failed is retried after a day, after the
// others.
func (db *DB) ArtistsToFetch(ctx context.Context, limit int) ([]string, error) {
	retryBefore := time.Now().Add(-LookupRetryAfter).UTC().Format(time.RFC3339)
	rows, err := db.QueryContext(ctx, `SELECT a.id FROM artists a
		LEFT JOIN track_artists ta ON ta.artist_id = a.id
		WHERE a.fetched_at IS NULL AND (a.lookup_failed_at IS NULL OR a.lookup_failed_at < ?)
		GROUP BY a.id
		ORDER BY a.lookup_failed_at IS NOT NULL, a.lookup_failed_at, count(ta.track_id) DESC, a.id
		LIMIT ?`, retryBefore, limit)
	if err != nil {
		return nil, err
	}
	return scanStrings(rows)
}

// LookupRetryAfter is how long a failed artist lookup waits before a retry.
const LookupRetryAfter = 24 * time.Hour

func (db *DB) CountArtistsToFetch(ctx context.Context) (int, error) {
	return countArtistsToFetch(ctx, db)
}

func countArtistsToFetch(ctx context.Context, q Querier) (int, error) {
	var n int
	err := q.QueryRowContext(ctx, `SELECT count(*) FROM artists WHERE fetched_at IS NULL`).Scan(&n)
	return n, err
}

// GenresLookEmpty reports whether enough full artist objects have been stored
// to tell that Spotify returns no genres at all (as development mode may).
// Per-artist lookups then buy nothing but images.
func (db *DB) GenresLookEmpty(ctx context.Context) (bool, error) {
	return GenresLookEmpty(ctx, db)
}

func GenresLookEmpty(ctx context.Context, q Querier) (bool, error) {
	const sample = 25
	var full, withGenres int
	err := q.QueryRowContext(ctx, `SELECT count(*), count(*) FILTER (WHERE genres <> '[]')
		FROM artists WHERE raw IS NOT NULL`).Scan(&full, &withGenres)
	return full >= sample && withGenres == 0, err
}
