package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Job is a stored scheduled job.
type Job struct {
	Name        string `json:"name"`
	Source      string `json:"-"`
	Definition  string `json:"-"`
	Hash        string `json:"hash"`
	File        string `json:"file"`
	State       string `json:"state"`
	Failures    int    `json:"failures"`
	LastRunAt   string `json:"last_run_at,omitempty"`
	LastResult  string `json:"last_result,omitempty"`
	LastMessage string `json:"last_message,omitempty"`
	CreatedAt   string `json:"created_at"`
	UpdatedAt   string `json:"updated_at"`
}

// Job states.
const (
	JobDisabled = "disabled"
	JobEnabled  = "enabled"
	JobPaused   = "paused"
)

const jobCols = `name, source, definition, hash, file, state, failures, coalesce(last_run_at, ''),
	coalesce(last_result, ''), coalesce(last_message, ''), created_at, updated_at`

func scanJob(row interface{ Scan(...any) error }) (*Job, error) {
	var j Job
	err := row.Scan(&j.Name, &j.Source, &j.Definition, &j.Hash, &j.File, &j.State, &j.Failures, &j.LastRunAt,
		&j.LastResult, &j.LastMessage, &j.CreatedAt, &j.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return &j, err
}

// SaveJob adds a job, disabled, or updates the one with its name. A job whose
// definition (hash) changed is disabled again: enabling is the approval of a
// definition. It reports whether the definition is new or changed.
func SaveJob(ctx context.Context, db *DB, j Job) (changed bool, err error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	old, err := scanJob(tx.QueryRowContext(ctx, `SELECT `+jobCols+` FROM jobs WHERE name = ?`, j.Name))
	if err != nil {
		return false, err
	}
	now := Now()
	switch {
	case old == nil:
		_, err = tx.ExecContext(ctx, `INSERT INTO jobs (name, source, definition, hash, file, state, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, j.Name, j.Source, j.Definition, j.Hash, j.File, JobDisabled, now, now)
		changed = true
	case old.Hash == j.Hash:
		_, err = tx.ExecContext(ctx, `UPDATE jobs SET source = ?, file = ?, updated_at = ? WHERE name = ?`, j.Source, j.File, now, j.Name)
	default:
		_, err = tx.ExecContext(ctx, `UPDATE jobs SET source = ?, definition = ?, hash = ?, file = ?, state = ?, failures = 0, updated_at = ?
			WHERE name = ?`, j.Source, j.Definition, j.Hash, j.File, JobDisabled, now, j.Name)
		changed = true
	}
	if err != nil {
		return false, err
	}
	return changed, tx.Commit()
}

// GetJob returns the named job, or nil.
func GetJob(ctx context.Context, q Querier, name string) (*Job, error) {
	return scanJob(q.QueryRowContext(ctx, `SELECT `+jobCols+` FROM jobs WHERE name = ?`, name))
}

// ListJobs returns every job by name.
func ListJobs(ctx context.Context, q Querier) ([]Job, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+jobCols+` FROM jobs ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Job{}
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *j)
	}
	return out, rows.Err()
}

// SetJobState enables, disables or pauses a job; enabling clears its count
// of failures. It reports whether the state changed.
func SetJobState(ctx context.Context, db *DB, name, state string) (bool, error) {
	res, err := db.ExecContext(ctx, `UPDATE jobs SET state = ?, failures = CASE WHEN ? = 'enabled' THEN 0 ELSE failures END, updated_at = ?
		WHERE name = ? AND state <> ?`, state, state, Now(), name, state)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// DeleteJob removes a job with its runs and the tracks it remembers. Its
// applies stay in plan_log.
func DeleteJob(ctx context.Context, db *DB, name string) (bool, error) {
	res, err := db.ExecContext(ctx, `DELETE FROM jobs WHERE name = ?`, name)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// FinishJobRun records a run's outcome on the job. A failure adds to its
// failures and pauses it once they reach pauseAfter; any other result
// resets them.
func FinishJobRun(ctx context.Context, db *DB, name, result, message string, pauseAfter int) (paused bool, err error) {
	failed := result == "failed"
	_, err = db.ExecContext(ctx, `UPDATE jobs SET last_run_at = ?, last_result = ?, last_message = ?,
		failures = CASE WHEN ? THEN failures + 1 ELSE 0 END WHERE name = ?`, Now(), result, nullString(message), failed, name)
	if err != nil || !failed {
		return false, err
	}
	res, err := db.ExecContext(ctx, `UPDATE jobs SET state = 'paused', updated_at = ? WHERE name = ? AND state = 'enabled' AND failures >= ?`,
		Now(), name, pauseAfter)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// JobRun is a job run that did something.
type JobRun struct {
	ID         int64  `json:"id"`
	Job        string `json:"job"`
	Result     string `json:"result"`
	PlanID     int64  `json:"plan_id,omitempty"`
	OpsHash    string `json:"-"`
	Added      int    `json:"added"`
	Removed    int    `json:"removed"`
	Message    string `json:"message,omitempty"`
	ReviewFile string `json:"review_file,omitempty"`
	CreatedAt  string `json:"created_at"`
}

const jobRunCols = `id, job, result, coalesce(plan_id, 0), ops_hash, added, removed, coalesce(message, ''), coalesce(review_file, ''), created_at`

func scanJobRun(row interface{ Scan(...any) error }) (*JobRun, error) {
	var r JobRun
	err := row.Scan(&r.ID, &r.Job, &r.Result, &r.PlanID, &r.OpsHash, &r.Added, &r.Removed, &r.Message, &r.ReviewFile, &r.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return &r, err
}

func nullInt(n int64) any {
	if n == 0 {
		return nil
	}
	return n
}

// InsertJobRun records a run that applied, stopped at its limits or failed.
func InsertJobRun(ctx context.Context, db *DB, r JobRun) (int64, error) {
	res, err := db.ExecContext(ctx, `INSERT INTO job_runs (job, result, plan_id, ops_hash, added, removed, message, review_file, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, r.Job, r.Result, nullInt(r.PlanID), r.OpsHash, r.Added, r.Removed,
		nullString(r.Message), nullString(r.ReviewFile), Now())
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// LatestJobRun returns the job's newest recorded run, or nil.
func LatestJobRun(ctx context.Context, q Querier, job string) (*JobRun, error) {
	return scanJobRun(q.QueryRowContext(ctx, `SELECT `+jobRunCols+` FROM job_runs WHERE job = ? ORDER BY id DESC LIMIT 1`, job))
}

// JobRuns returns the job's recorded runs, newest first, at most limit
// (0 for all).
func JobRuns(ctx context.Context, q Querier, job string, limit int) ([]JobRun, error) {
	if limit <= 0 {
		limit = -1
	}
	rows, err := q.QueryContext(ctx, `SELECT `+jobRunCols+` FROM job_runs WHERE job = ? ORDER BY id DESC LIMIT ?`, job, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []JobRun{}
	for rows.Next() {
		r, err := scanJobRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *r)
	}
	return out, rows.Err()
}

// AddJobTracks remembers tracks a job's add step put in (or found in) a
// playlist.
func AddJobTracks(ctx context.Context, db *DB, job, playlistID string, uris []string, planID int64) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := Now()
	for _, u := range uris {
		if _, err := tx.ExecContext(ctx, `INSERT INTO job_tracks (job, playlist_id, uri, plan_id, added_at) VALUES (?, ?, ?, ?, ?)
			ON CONFLICT DO NOTHING`, job, playlistID, u, nullInt(planID), now); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// JobTracks returns the tracks a job remembers for a playlist.
func JobTracks(ctx context.Context, q Querier, job, playlistID string) (map[string]bool, error) {
	rows, err := q.QueryContext(ctx, `SELECT uri FROM job_tracks WHERE job = ? AND playlist_id = ?`, job, playlistID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var u string
		if err := rows.Scan(&u); err != nil {
			return nil, err
		}
		out[u] = true
	}
	return out, rows.Err()
}

// JobApplyRetention is how long the plan_log applies of jobs are kept.
const JobApplyRetention = 30 * 24 * time.Hour

// JobFilePrefix marks plan_log rows written by jobs: file is 'job:<name>'.
const JobFilePrefix = "job:"

// PruneJobApplies deletes finished job applies older than keep, and the
// checks of job plans. Stopped applies stay, so the job can resume them, as
// do applies of plans written by hand.
func PruneJobApplies(ctx context.Context, db *DB, keep time.Duration) (int64, error) {
	cutoff := time.Now().Add(-keep).UTC().Format(time.RFC3339)
	res, err := db.ExecContext(ctx, `DELETE FROM plan_log WHERE substr(file, 1, 4) = ? AND created_at < ?
		AND (action = 'check' OR status = 'ok')`, JobFilePrefix, cutoff)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// StoppedApply returns the newest apply of the job that stopped part way,
// was not replaced by a later check or apply of its plan, and was not
// abandoned (AbandonApply), or nil.
func StoppedApply(ctx context.Context, q Querier, job string) (*PlanLog, error) {
	return scanPlanLog(q.QueryRowContext(ctx, `SELECT `+planLogCols+` FROM plan_log WHERE file = ? AND action = 'apply' AND status <> 'ok'
		AND id = (SELECT max(l.id) FROM plan_log l WHERE l.plan_hash = plan_log.plan_hash)
		AND id > coalesce((SELECT abandoned_plan_id FROM jobs WHERE name = ?), 0)
		ORDER BY id DESC LIMIT 1`, JobFilePrefix+job, job))
}

// AbandonApply makes the job stop trying to resume a stopped apply (and
// any before it).
func AbandonApply(ctx context.Context, db *DB, job string, planID int64) error {
	_, err := db.ExecContext(ctx, `UPDATE jobs SET abandoned_plan_id = max(abandoned_plan_id, ?) WHERE name = ?`, planID, job)
	return err
}
