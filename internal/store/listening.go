package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"time"
)

// MilliTime is how plays.played_at and top capture times are stored: UTC
// with milliseconds, so values compare correctly as text.
const MilliTime = "2006-01-02T15:04:05.000Z"

// NormalizePlayedAt converts a Spotify played_at timestamp to MilliTime.
func NormalizePlayedAt(s string) (string, error) {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return "", err
	}
	return t.UTC().Format(MilliTime), nil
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

// CaptureTop records a top-items capture for kind ("artist" or "track") and
// range unless the ranking is the same as the latest one (an empty ranking is
// recorded too). ids are best first. It reports whether a capture was stored.
func CaptureTop(ctx context.Context, tx *sql.Tx, kind, rng string, ids []string, now string) (bool, error) {
	var latest sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT max(captured_at) FROM top_captures WHERE kind = ? AND range = ?`, kind, rng).Scan(&latest); err != nil {
		return false, err
	}
	if latest.Valid {
		rows, err := tx.QueryContext(ctx, `SELECT item_id FROM top_items WHERE kind = ? AND range = ? AND captured_at = ? ORDER BY rank`, kind, rng, latest.String)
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
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO top_captures (kind, range, captured_at, size) VALUES (?, ?, ?, ?)`, kind, rng, now, len(ids)); err != nil {
		return false, err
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

// PlayGap is a stretch of time in which plays may have been lost because 50
// or more happened between syncs.
type PlayGap struct {
	After      string `json:"after"`
	Before     string `json:"before"`
	DetectedAt string `json:"detected_at"`
}

const maxPlayGaps = 50

// RecordPlayGap remembers a gap in sync_state (the newest 50 are kept), so
// it outlives the step result that first reported it.
func RecordPlayGap(ctx context.Context, db *DB, after, before string) error {
	return db.Tx(ctx, func(tx *sql.Tx) error {
		gaps, err := playGaps(ctx, tx)
		if err != nil {
			return err
		}
		gaps = append(gaps, PlayGap{After: after, Before: before, DetectedAt: Now()})
		if len(gaps) > maxPlayGaps {
			gaps = gaps[len(gaps)-maxPlayGaps:]
		}
		data, err := json.Marshal(gaps)
		if err != nil {
			return err
		}
		return SetState(ctx, tx, "plays.gaps", string(data))
	})
}

// PlayGaps lists recorded gaps, oldest first.
func PlayGaps(ctx context.Context, q Querier) ([]PlayGap, error) {
	return playGaps(ctx, q)
}

func playGaps(ctx context.Context, q Querier) ([]PlayGap, error) {
	var raw sql.NullString
	err := q.QueryRowContext(ctx, `SELECT value FROM sync_state WHERE key = 'plays.gaps'`).Scan(&raw)
	if err != nil && err != sql.ErrNoRows {
		return nil, err
	}
	gaps := []PlayGap{}
	if raw.Valid && raw.String != "" {
		if err := json.Unmarshal([]byte(raw.String), &gaps); err != nil {
			return []PlayGap{}, nil
		}
	}
	return gaps, nil
}
