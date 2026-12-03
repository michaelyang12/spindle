package syncer

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"time"

	"github.com/michaelyang12/spindle/internal/spotify"
	"github.com/michaelyang12/spindle/internal/store"
)

// Backoff is a recorded request from Spotify not to call it before Until.
// Bucket is the quota bucket it covers; empty means every request (a rate
// limit, or a record from before spindle kept them per bucket).
type Backoff struct {
	Bucket string    `json:"bucket,omitempty"`
	Until  time.Time `json:"until"`
	Reason string    `json:"reason"`
}

func backoffKeys(bucket string) (until, reason string) {
	if bucket == "" {
		return "ratelimit.until", "ratelimit.reason"
	}
	return "ratelimit." + bucket + ".until", "ratelimit." + bucket + ".reason"
}

// Back-offs recorded when Spotify sends no Retry-After.
const (
	DefaultRateLimitWait = time.Minute
	DefaultQuotaWait     = time.Hour
)

// RecordRateLimit stores when Spotify may be called again after rl: for
// rl's bucket when it is a quota error, else for every request. Without a
// Retry-After, quota errors wait an hour and rate limits a minute.
func RecordRateLimit(ctx context.Context, db *store.DB, rl *spotify.RateLimitError) error {
	wait := rl.RetryAfter
	if wait == 0 {
		wait = DefaultRateLimitWait
		if rl.Quota {
			wait = DefaultQuotaWait
		}
	}
	untilKey, reasonKey := backoffKeys(rl.Bucket)
	until := time.Now().Add(wait).UTC().Format(time.RFC3339)
	return db.Tx(ctx, func(tx *sql.Tx) error {
		if err := store.SetState(ctx, tx, untilKey, until); err != nil {
			return err
		}
		return store.SetState(ctx, tx, reasonKey, rl.Error())
	})
}

// Backoffs returns the back-offs still in force, the app-wide one first.
func Backoffs(ctx context.Context, db *store.DB) ([]Backoff, error) {
	var out []Backoff
	for _, b := range append([]string{""}, spotify.Buckets...) {
		untilKey, reasonKey := backoffKeys(b)
		v, err := db.GetState(ctx, untilKey)
		if err != nil {
			return nil, err
		}
		t, err := time.Parse(time.RFC3339, v)
		if v == "" || err != nil || !t.After(time.Now()) {
			continue
		}
		reason, err := db.GetState(ctx, reasonKey)
		if err != nil {
			return nil, err
		}
		out = append(out, Backoff{Bucket: b, Until: t, Reason: reason})
	}
	return out, nil
}

// BackedOff returns the latest-ending back-off that blocks a request in any
// of buckets (the app-wide one blocks them all); ok is false when none
// does.
func BackedOff(ctx context.Context, db *store.DB, buckets ...string) (b Backoff, ok bool, err error) {
	all, err := Backoffs(ctx, db)
	if err != nil {
		return Backoff{}, false, err
	}
	for _, x := range all {
		if (x.Bucket == "" || slices.Contains(buckets, x.Bucket)) && x.Until.After(b.Until) {
			b, ok = x, true
		}
	}
	return b, ok, nil
}

// EndBackoffs ends the back-offs that api's requests show to be over, for a
// command that called Spotify and finished with err (nil on success). A
// back-off ends at the first response other than a 429 in its scope (any
// response ends the app-wide one), whichever command receives it. The
// back-off a rate limit in err records stays: its 429 came last.
func EndBackoffs(ctx context.Context, db *store.DB, api *spotify.Client, err error) error {
	var keep []string
	var rl *spotify.RateLimitError
	if errors.As(err, &rl) {
		keep = append(keep, rl.Bucket)
	}
	return ClearRateLimits(ctx, db, api, keep...)
}

// ClearRateLimits forgets the back-offs Spotify has since shown to be over:
// a bucket's once it answered a request in that bucket, and the app-wide
// one once it answered any request. keep names back-offs recorded during
// this run ("" for the app-wide one), which stay.
func ClearRateLimits(ctx context.Context, db *store.DB, api *spotify.Client, keep ...string) error {
	if api == nil {
		return nil
	}
	var keys []string
	if api.AnsweredAny() > 0 && !slices.Contains(keep, "") {
		u, r := backoffKeys("")
		keys = append(keys, u, r)
	}
	for _, b := range spotify.Buckets {
		if api.Answered(b) > 0 && !slices.Contains(keep, b) {
			u, r := backoffKeys(b)
			keys = append(keys, u, r)
		}
	}
	for _, k := range keys {
		if _, err := db.ExecContext(ctx, `DELETE FROM sync_state WHERE key = ?`, k); err != nil {
			return err
		}
	}
	return nil
}
