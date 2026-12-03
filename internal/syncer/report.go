package syncer

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"time"

	"github.com/michaelyang12/spindle/internal/contract"
	"github.com/michaelyang12/spindle/internal/spotify"
	"github.com/michaelyang12/spindle/internal/store"
)

// stepResultKey is the sync_state key holding a step's last result in the
// contract's form (contract.SyncStepResult).
func stepResultKey(step string) string { return "step." + step + ".result" }

func (s *Syncer) contractStep(r StepResult) contract.SyncStepResult {
	return contractStepWith(r, s.Describe)
}

// contractStepWith converts r, describing its error with describe (nil
// for the minimal classification).
func contractStepWith(r StepResult, describe func(error) contract.EmbeddedError) contract.SyncStepResult {
	out := contract.SyncStepResult{Step: r.Step, Status: r.Status}
	if r.Status == contract.StepSkipped {
		out.Skip = contractSkip(*r.Skip)
		return out
	}
	if r.Err != nil {
		if describe == nil {
			describe = minimalDescribe
		}
		e := describe(r.Err)
		out.Error = &e
	}
	reqs := r.Requests
	if reqs.ByBucket == nil {
		reqs.ByBucket = map[string]int64{}
	}
	ms := r.Duration.Milliseconds()
	out.Counts, out.Requests, out.DurationMS, out.FinishedAt = typedCounts(r.Step, r.Counts), &reqs, &ms, contract.TimeOrNull(r.FinishedAt)
	return out
}

func contractSkip(sk Skip) *contract.StepSkip {
	out := &contract.StepSkip{Reason: sk.Reason}
	if sk.Code != "" {
		code := sk.Code
		out.Code = &code
	}
	if sk.Reason == contract.SkipNotDue {
		out.DueAt = contract.TimeOrNull(sk.DueAt)
	}
	if sk.Backoff != nil {
		b := sk.Backoff.Contract()
		out.Backoff = &b
	}
	if sk.StoppedBy != "" {
		by := sk.StoppedBy
		out.StoppedBy = &by
	}
	return out
}

// typedCounts converts a step's measured counts to the contract's typed
// counts; a count the step never set is null.
func typedCounts(step string, c map[string]int) any {
	get := func(k string) *int {
		if v, ok := c[k]; ok {
			return &v
		}
		return nil
	}
	saved := func(name string) contract.SavedCounts {
		return contract.SavedCounts{TotalCount: get(name), AddedCount: get(name + "_added"), RemovedCount: get(name + "_removed")}
	}
	switch step {
	case "plays":
		return contract.PlaysCounts{StoredCount: get("plays"), AddedCount: get("plays_added")}
	case "library":
		return contract.LibraryCounts{SavedTracks: saved("tracks"), SavedAlbums: saved("albums"),
			FollowedArtists: contract.FollowedCounts{TotalCount: get("followed"), RemovedCount: get("followed_removed")}}
	case "playlists":
		return contract.PlaylistsCounts{TotalCount: get("playlists"), UpdatedCount: get("playlists_updated"),
			RemovedCount: get("playlists_removed"), FailedCount: get("playlist_errors")}
	case "top":
		return contract.TopCounts{CapturedCount: get("top_captures")}
	}
	return nil
}

// minimalDescribe classifies the errors a step can fail with, for a
// Syncer without Describe (tests); the CLI describes them in full.
func minimalDescribe(err error) contract.EmbeddedError {
	code := contract.Internal
	var retry *contract.Retry
	var rl *spotify.RateLimitError
	var ae *spotify.APIError
	var ne net.Error
	switch {
	case errors.As(err, &rl):
		b := BackoffFor(rl, time.Now())
		code = contract.Code(b.Cause)
		retry = contract.NewRetry(b.Until, rl.RetryAfter, rl.Bucket, code, b.Source)
	case errors.Is(err, spotify.ErrNotLoggedIn), errors.Is(err, spotify.ErrReauth), errors.As(err, &ae) && ae.Status == 401:
		code = contract.AuthRequired
	case errors.As(err, &ae) && ae.Status == 403:
		code = contract.Forbidden
	case errors.Is(err, context.Canceled):
		code = contract.Interrupted
	case errors.As(err, &ae) && ae.Status >= 500, errors.As(err, &ne):
		code = contract.SpotifyUnavailable
		retry = contract.NewRetry(time.Now().Add(time.Minute), 0, "", code, "heuristic")
	}
	return contract.EmbeddedError{Code: code, ExitCode: code.ExitCode(), Message: err.Error(), Retry: retry}
}

// recordStep stores the step's result for sync status, and for a step that
// ran, when it last succeeded or the code it last failed with.
func recordStep(ctx context.Context, db *store.DB, r StepResult) error {
	data, err := json.Marshal(r.Contract)
	if err != nil {
		return err
	}
	return db.Tx(ctx, func(tx *sql.Tx) error {
		if err := store.SetState(ctx, tx, stepResultKey(r.Step), string(data)); err != nil {
			return err
		}
		switch r.Status {
		case contract.StepOK:
			if err := store.SetState(ctx, tx, store.StepOKKey(r.Step), r.FinishedAt.UTC().Format(store.MilliTime)); err != nil {
				return err
			}
			_, err := tx.ExecContext(ctx, `DELETE FROM sync_state WHERE key = ?`, store.StepErrorKey(r.Step))
			return err
		case contract.StepError:
			return store.SetState(ctx, tx, store.StepErrorKey(r.Step), string(r.Contract.Error.Code))
		}
		return nil
	})
}

func summarize(r StepResult) string {
	if r.Skip != nil {
		return "skipped: " + SkipText(*r.Skip)
	}
	parts := []string{CountsSummary(r.Counts), fmt.Sprintf("requests=%d", r.Requests.Sent), r.Duration.Round(time.Millisecond).String()}
	for _, w := range r.Warnings {
		parts = append(parts, "warning: "+w.Message)
	}
	if r.Err != nil {
		parts = append(parts, "error: "+r.Err.Error())
	}
	return strings.TrimSpace(strings.Join(parts, " "))
}

// SkipText says why a step was skipped, for people.
func SkipText(sk Skip) string {
	switch sk.Reason {
	case contract.SkipNotDue:
		return fmt.Sprintf("not due until %s (--only runs it now)", sk.DueAt.Local().Format("2006-01-02 15:04"))
	case contract.SkipBackedOff:
		return fmt.Sprintf("not calling Spotify until %s (%s); --force overrides", sk.Backoff.Until.Local().Format("2006-01-02 15:04"), sk.Backoff.Reason)
	case contract.SkipBucketExhausted:
		return "Spotify reported its " + cmp.Or(sk.Backoff.Bucket, "account") + " quota used up earlier in this run"
	case contract.SkipStoppedAfterRateLimit:
		return "Spotify rate-limited " + sk.StoppedBy + "; not calling it again this run"
	case contract.SkipStoppedAfterError:
		if sk.StoppedBy == "" {
			return string(sk.Code)
		}
		return sk.StoppedBy + " failed (" + string(sk.Code) + ")"
	}
	return sk.Reason
}

// CountsSummary renders the non-zero counts as sorted key=value pairs.
func CountsSummary(counts map[string]int) string {
	keys := make([]string, 0, len(counts))
	for k, v := range counts {
		if v != 0 {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = fmt.Sprintf("%s=%d", k, counts[k])
	}
	return strings.Join(parts, " ")
}
