package store

import (
	"context"
	"database/sql"
	"strconv"
	"time"

	"github.com/michaelyang12/spindle/internal/contract"
	"github.com/michaelyang12/spindle/internal/spotify"
)

// Backoff is a recorded request from Spotify not to call it before Until
// (G4). Bucket is the quota bucket it covers; "" means every request (a
// rate limit, an account quota, or a record from before spindle kept them
// per bucket).
type Backoff struct {
	Bucket string    `json:"bucket,omitempty"`
	Until  time.Time `json:"until"`
	Reason string    `json:"reason"`
	// Cause is rate_limited or quota_exceeded; "" for a record an older
	// spindle made.
	Cause string `json:"-"`
	// RecordedAt is when the 429 arrived; zero for an older record.
	RecordedAt time.Time `json:"-"`
	// RetryAfter is Spotify's Retry-After; zero when it sent none.
	RetryAfter time.Duration `json:"-"`
	// Source is header, default, or recorded (an older record).
	Source string `json:"-"`
}

// backoffKey is the sync_state key of one field of a back-off.
func backoffKey(bucket, field string) string {
	if bucket == "" {
		return "ratelimit." + field
	}
	return "ratelimit." + bucket + "." + field
}

var backoffFields = []string{"until", "reason", "cause", "recorded_at", "retry_after", "source"}

// RecordBackoff stores b, replacing any back-off of its scope.
func RecordBackoff(ctx context.Context, db *DB, b Backoff) error {
	values := map[string]string{
		"until":       b.Until.UTC().Format(MilliTime),
		"reason":      b.Reason,
		"cause":       b.Cause,
		"recorded_at": b.RecordedAt.UTC().Format(MilliTime),
		"retry_after": strconv.Itoa(int(b.RetryAfter / time.Second)),
		"source":      b.Source,
	}
	return db.Tx(ctx, func(tx *sql.Tx) error {
		for _, f := range backoffFields {
			if err := SetState(ctx, tx, backoffKey(b.Bucket, f), values[f]); err != nil {
				return err
			}
		}
		return nil
	})
}

// ClearBackoffs forgets the back-offs of the given scopes ("" for the
// app-wide one).
func ClearBackoffs(ctx context.Context, db *DB, buckets ...string) error {
	for _, b := range buckets {
		for _, f := range backoffFields {
			if _, err := db.ExecContext(ctx, `DELETE FROM sync_state WHERE key = ?`, backoffKey(b, f)); err != nil {
				return err
			}
		}
	}
	return nil
}

// ReadBackoffs returns the back-offs in force at now: the app-wide one
// first, then by bucket in spotify.Buckets order.
func ReadBackoffs(ctx context.Context, q Querier, now time.Time) ([]Backoff, error) {
	var out []Backoff
	for _, bucket := range append([]string{""}, spotify.Buckets...) {
		v, err := stateValues(ctx, q, bucket)
		if err != nil {
			return nil, err
		}
		until, err := time.Parse(time.RFC3339Nano, v["until"])
		if err != nil || !until.After(now) {
			continue
		}
		b := Backoff{Bucket: bucket, Until: until, Reason: v["reason"], Cause: v["cause"], Source: v["source"]}
		if t, err := time.Parse(time.RFC3339Nano, v["recorded_at"]); err == nil {
			b.RecordedAt = t
		}
		if n, err := strconv.Atoi(v["retry_after"]); err == nil {
			b.RetryAfter = time.Duration(n) * time.Second
		}
		if b.Source == "" {
			b.Source = "recorded"
		}
		out = append(out, b)
	}
	return out, nil
}

func stateValues(ctx context.Context, q Querier, bucket string) (map[string]string, error) {
	out := map[string]string{}
	for _, f := range backoffFields {
		var v string
		err := q.QueryRowContext(ctx, `SELECT value FROM sync_state WHERE key = ?`, backoffKey(bucket, f)).Scan(&v)
		if err != nil && err != sql.ErrNoRows {
			return nil, err
		}
		out[f] = v
	}
	return out, nil
}

// Blocks reports whether b holds requests in bucket.
func (b Backoff) Blocks(bucket string) bool { return b.Bucket == "" || b.Bucket == bucket }

// Contract is b as the contract reports it.
func (b Backoff) Contract() contract.Backoff {
	out := contract.Backoff{Scope: "all", Until: contract.Time(b.Until), RecordedAt: contract.TimeOrNull(b.RecordedAt),
		Source: b.Source, Blocks: contract.BackoffBlocks{Steps: contract.BlockedSteps(b.Bucket), Commands: contract.BlockedCommands(b.Bucket)}}
	if b.Bucket != "" {
		bucket := b.Bucket
		out.Scope, out.Bucket = "bucket", &bucket
	}
	if b.Cause != "" {
		cause := b.Cause
		out.Cause = &cause
	}
	if b.RetryAfter > 0 {
		s := int(b.RetryAfter / time.Second)
		out.RetryAfterSeconds = &s
	}
	return out
}
