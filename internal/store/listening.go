package store

import (
	"context"
	"database/sql"
	"slices"
	"time"
)

// PlayTimeFormat is how plays.played_at is stored: UTC with milliseconds,
// so values compare correctly as text.
const PlayTimeFormat = "2006-01-02T15:04:05.000Z"

// NormalizePlayedAt converts a Spotify played_at timestamp to PlayTimeFormat.
func NormalizePlayedAt(s string) (string, error) {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return "", err
	}
	return t.UTC().Format(PlayTimeFormat), nil
}

// InsertPlay records a play and reports whether it was new. The track must
// already be stored.
func InsertPlay(ctx context.Context, q execer, playedAt, trackID, contextURI string) (bool, error) {
	res, err := q.ExecContext(ctx, `INSERT INTO plays (played_at, track_id, context_uri) VALUES (?, ?, ?)
		ON CONFLICT DO NOTHING`, playedAt, trackID, nullString(contextURI))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// TopRanges are Spotify's top-items time ranges, shortest first.
var TopRanges = []string{"short_term", "medium_term", "long_term"}

// CaptureTop stores a new top-items capture for kind ("artist" or "track")
// and range, unless the ranking is empty or the same as the latest one. ids
// are best first. It reports whether a capture was stored.
func CaptureTop(ctx context.Context, tx *sql.Tx, kind, rng string, ids []string, now string) (bool, error) {
	if len(ids) == 0 {
		return false, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT item_id FROM top_current WHERE kind = ? AND range = ? ORDER BY rank`, kind, rng)
	if err != nil {
		return false, err
	}
	prev, err := scanStrings(rows)
	if err != nil {
		return false, err
	}
	if slices.Equal(prev, ids) {
		return false, nil
	}
	for i, id := range ids {
		if _, err := tx.ExecContext(ctx, `INSERT INTO top_items (kind, range, rank, item_id, captured_at) VALUES (?, ?, ?, ?, ?)`,
			kind, rng, i+1, id, now); err != nil {
			return false, err
		}
	}
	return true, nil
}

func (db *DB) CountPlays(ctx context.Context) (int, error) {
	var n int
	err := db.QueryRowContext(ctx, `SELECT count(*) FROM plays`).Scan(&n)
	return n, err
}
