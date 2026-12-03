package syncer

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/michaelyang12/spindle/internal/contract"
	"github.com/michaelyang12/spindle/internal/store"
)

// lastAttemptKey holds the last sync run as a LastAttempt.
const lastAttemptKey = "sync.last_attempt"

// LastAttempt is the last sync run, recorded even when it failed before
// any step (G5). ErrorCode is nil when the run exited 0.
type LastAttempt struct {
	At        string         `json:"at"`
	Outcome   string         `json:"outcome"`
	ErrorCode *contract.Code `json:"error_code"`
}

// RecordAttempt stores a as the last sync run.
func RecordAttempt(ctx context.Context, db *store.DB, a LastAttempt) error {
	data, err := json.Marshal(a)
	if err != nil {
		return err
	}
	return store.SetState(ctx, db, lastAttemptKey, string(data))
}

// ReadAttempt returns the last sync run, nil when none was recorded.
func ReadAttempt(ctx context.Context, q store.Querier) (*LastAttempt, error) {
	raw, err := state(ctx, q, lastAttemptKey)
	if err != nil || raw == "" {
		return nil, err
	}
	var a LastAttempt
	if json.Unmarshal([]byte(raw), &a) != nil || a.At == "" {
		return nil, nil
	}
	return &a, nil
}

// Account is the Spotify account the database belongs to, as a sync
// stored it.
type Account struct {
	UserID      string  `json:"user_id"`
	DisplayName *string `json:"display_name"`
}

// ReadAccount returns the stored account, nil before a sync stored one.
func ReadAccount(ctx context.Context, q store.Querier) (*Account, error) {
	id, err := state(ctx, q, "me.id")
	if err != nil || id == "" {
		return nil, err
	}
	name, err := state(ctx, q, "me.display_name")
	out := &Account{UserID: id}
	if name != "" {
		out.DisplayName = &name
	}
	return out, err
}

// ReadStepResults returns each step's last recorded result, nil for a step
// that never ran (or last ran under an older spindle).
func ReadStepResults(ctx context.Context, q store.Querier) (map[string]*contract.SyncStepResult, error) {
	out := map[string]*contract.SyncStepResult{}
	for _, name := range Steps {
		raw, err := state(ctx, q, stepResultKey(name))
		if err != nil {
			return nil, err
		}
		var r contract.SyncStepResult
		if raw != "" && json.Unmarshal([]byte(raw), &r) == nil {
			out[name] = &r
		}
	}
	return out, nil
}

// RecordResults stores results as the steps' last runs, for a run that
// stopped before its first step (SkipAll).
func RecordResults(ctx context.Context, db *store.DB, results []StepResult) error {
	var errs []error
	for _, r := range results {
		errs = append(errs, recordStep(ctx, db, r))
	}
	return errors.Join(errs...)
}

func state(ctx context.Context, q store.Querier, key string) (string, error) {
	var v string
	err := q.QueryRowContext(ctx, `SELECT value FROM sync_state WHERE key = ?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return v, err
}
