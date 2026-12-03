package syncer

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/michaelyang12/spindle/internal/contract"
	"github.com/michaelyang12/spindle/internal/spotify"
	"github.com/michaelyang12/spindle/internal/store"
)

// Backoff is a recorded request from Spotify not to call it before Until
// (store.Backoff).
type Backoff = store.Backoff

// Back-offs recorded when Spotify sends no Retry-After.
const (
	DefaultRateLimitWait = time.Minute
	DefaultQuotaWait     = time.Hour
)

// BackoffFor is the back-off rl asks for, recorded at now: for rl's bucket
// when it is a quota error, else for every request. Without a Retry-After,
// quota errors wait an hour and rate limits a minute.
func BackoffFor(rl *spotify.RateLimitError, now time.Time) Backoff {
	wait, source := rl.RetryAfter, "header"
	if wait == 0 {
		wait, source = DefaultRateLimitWait, "default"
		if rl.Quota {
			wait = DefaultQuotaWait
		}
	}
	cause := string(contract.RateLimited)
	if rl.Quota {
		cause = string(contract.QuotaExceeded)
	}
	return Backoff{Bucket: rl.Bucket, Until: now.Add(wait), Reason: rl.Error(), Cause: cause,
		RecordedAt: now, RetryAfter: rl.RetryAfter, Source: source}
}

// RecordRateLimit stores when Spotify may be called again after rl.
func RecordRateLimit(ctx context.Context, db *store.DB, rl *spotify.RateLimitError) error {
	_, err := recordRateLimit(ctx, db, rl)
	return err
}

func recordRateLimit(ctx context.Context, db *store.DB, rl *spotify.RateLimitError) (Backoff, error) {
	b := BackoffFor(rl, time.Now())
	return b, store.RecordBackoff(ctx, db, b)
}

// Backoffs returns the back-offs still in force, the app-wide one first.
func Backoffs(ctx context.Context, db *store.DB) ([]Backoff, error) {
	return store.ReadBackoffs(ctx, db, time.Now())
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
	var clear []string
	if api.AnsweredAny() > 0 && !slices.Contains(keep, "") {
		clear = append(clear, "")
	}
	for _, b := range spotify.Buckets {
		if api.Answered(b) > 0 && !slices.Contains(keep, b) {
			clear = append(clear, b)
		}
	}
	return store.ClearBackoffs(ctx, db, clear...)
}
