package job

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/michaelyang12/spindle/internal/plan"
	"github.com/michaelyang12/spindle/internal/spotify"
	"github.com/michaelyang12/spindle/internal/store"
	"github.com/michaelyang12/spindle/internal/syncer"
)

// Run outcomes.
const (
	Applied   = "applied"
	Nothing   = "nothing"
	OverLimit = "over_limit"
	Failed    = "failed"
	// Skipped: Spotify asked spindle to wait, or has not caught up with
	// the last apply; the job runs again at the next scheduled run.
	Skipped = "skipped"
	// DryRun: checked, not applied.
	DryRun = "dry_run"
)

// PauseAfter is how many failed runs in a row pause a job.
const PauseAfter = 3

// Options adjusts a run. ReviewDir is where a run over its limits writes
// the plan for review.
type Options struct {
	DryRun       bool
	IgnoreLimits bool
	ReviewDir    string
	Now          time.Time
}

// Result is how a run went. Err is why it failed or was skipped; Fix is
// the command that resolves it.
type Result struct {
	Job        string         `json:"job"`
	Outcome    string         `json:"result"`
	Message    string         `json:"message,omitempty"`
	Fix        string         `json:"fix,omitempty"`
	Added      int            `json:"added"`
	Removed    int            `json:"removed"`
	PlanID     int64          `json:"plan_id,omitempty"`
	Resumed    int64          `json:"resumed_plan_id,omitempty"`
	ReviewFile string         `json:"review_file,omitempty"`
	Paused     bool           `json:"paused,omitempty"`
	Steps      []StepResult   `json:"steps"`
	Check      *plan.Checked  `json:"check,omitempty"`
	Plan       *plan.Plan     `json:"plan,omitempty"`
	Applied    *plan.Applied  `json:"apply,omitempty"`
	Warnings   []string       `json:"warnings"`
	Problems   []plan.Problem `json:"-"`
	Err        error          `json:"-"`
}

// File is the plan_log file of a job's plans.
func File(name string) string { return store.JobFilePrefix + name }

// Run runs a resolved job once: it resumes an apply of the job that stopped,
// then builds the plan from the queries, checks it (leaving out what is
// already so), and applies it unless it is over the job's limits or opts
// asks for a dry run. The caller holds the sync lock. Unless dry, the
// outcome is recorded on the job.
func Run(ctx context.Context, db *store.DB, api *spotify.Client, j *Job, opts Options) (*Result, error) {
	if opts.Now.IsZero() {
		opts.Now = time.Now()
	}
	r := &runner{db: db, api: api, j: j, opts: opts, res: &Result{Job: j.Name, Steps: []StepResult{}, Warnings: []string{}}}
	err := r.run(ctx)
	if err != nil {
		r.classify(err)
	}
	if opts.DryRun || r.res.Outcome == Skipped {
		return r.res, nil
	}
	return r.res, r.record(ctx)
}

// runner is one run of a job.
type runner struct {
	db   *store.DB
	api  *spotify.Client
	j    *Job
	opts Options
	res  *Result
}

func (r *runner) file() string { return File(r.j.Name) }

func (r *runner) run(ctx context.Context) error {
	if !r.opts.DryRun {
		if err := r.resume(ctx); err != nil {
			return err
		}
	}
	rendered, err := Render(ctx, r.db, r.j, r.opts.Now)
	if err != nil {
		r.res.Fix = "spindle job run " + r.j.Name + " --dry-run"
		return err
	}
	r.res.Steps = rendered.Steps
	p := rendered.Plan
	if len(p.Ops) == 0 {
		r.res.Outcome = Nothing
		if r.res.Resumed != 0 {
			r.res.Outcome = Applied
		}
		return nil
	}
	r.res.Plan = p
	if err := r.gate(ctx); err != nil {
		return err
	}
	chk, err := plan.Check(ctx, r.db, r.api, r.file(), p, plan.CheckOptions{Settle: true})
	if err != nil {
		return err
	}
	syncer.ClearRateLimits(ctx, r.db, r.api)
	r.res.Check = chk
	for _, pc := range chk.Playlists {
		r.res.Added += len(pc.Added)
		r.res.Removed += len(pc.Removed)
	}
	switch {
	case chk.Requests == 0:
		r.res.Outcome = Nothing
		if r.res.Resumed != 0 {
			r.res.Outcome = Applied
		}
		if r.opts.DryRun {
			return nil
		}
		return r.remember(ctx, p, 0)
	case !r.opts.IgnoreLimits && (r.res.Added > r.j.Limits.Added() || r.res.Removed > r.j.Limits.Removed()):
		return r.overLimit(ctx, p)
	case r.opts.DryRun:
		r.res.Outcome = DryRun
		return nil
	}
	applied, err := plan.Apply(ctx, r.db, r.api, r.file(), p, plan.ApplyOptions{})
	if err != nil {
		return err
	}
	r.res.Outcome, r.res.Applied, r.res.PlanID = Applied, applied, applied.PlanID
	r.rememberApplied(ctx, p, applied.PlanID)
	return nil
}

// rememberApplied remembers an applied plan's adds; failing to is a warning,
// as the apply itself went through.
func (r *runner) rememberApplied(ctx context.Context, p *plan.Plan, planID int64) {
	if err := r.remember(context.WithoutCancel(ctx), p, planID); err != nil {
		r.res.Warnings = append(r.res.Warnings, fmt.Sprintf("plan %d was applied, but its tracks were not remembered (%v); a later run may add again a track removed by hand", planID, err))
	}
}

// gate skips the run while Spotify asked spindle to wait.
func (r *runner) gate(ctx context.Context) error {
	b, ok, err := syncer.BackedOff(ctx, r.db, spotify.BucketPlaylists)
	if err != nil || !ok {
		return err
	}
	return &skipError{fmt.Sprintf("Spotify asked spindle to wait until %s (%s)", b.Until.Local().Format("2006-01-02 15:04"), b.Reason)}
}

type skipError struct{ msg string }

func (e *skipError) Error() string { return e.msg }

// resume finishes an apply of this job that stopped part way.
// A stopped apply made under another definition is abandoned rather than
// resumed: enabling a job approves its definition only. So is one that can
// no longer resume safely (its playlists changed since); the fresh plan
// this run builds starts from the playlists as they are.
func (r *runner) resume(ctx context.Context) error {
	row, err := store.StoppedApply(ctx, r.db, r.j.Name)
	if err != nil || row == nil {
		return err
	}
	p, err := plan.Parse([]byte(row.Plan))
	if err != nil || !madeBy(p, r.j) {
		r.res.Warnings = append(r.res.Warnings, fmt.Sprintf("plan %d stopped part way under an earlier definition of the job; it was left as it stopped", row.ID))
		return store.AbandonApply(ctx, r.db, r.j.Name, row.ID)
	}
	if err := r.gate(ctx); err != nil {
		return err
	}
	applied, err := plan.Apply(ctx, r.db, r.api, r.file(), p, plan.ApplyOptions{})
	var se *plan.StateError
	if errors.As(err, &se) && !errors.Is(se.Err, plan.ErrStaleRead) && !errors.Is(se.Err, plan.ErrBackedOff) {
		r.res.Warnings = append(r.res.Warnings, fmt.Sprintf("plan %d stopped part way and cannot resume (%s); it was left as it stopped", row.ID, se.Msg))
		return store.AbandonApply(ctx, r.db, r.j.Name, row.ID)
	}
	if err != nil {
		return err
	}
	r.res.Resumed, r.res.PlanID, r.res.Applied = applied.PlanID, applied.PlanID, applied
	r.rememberApplied(ctx, p, applied.PlanID)
	return nil
}

// remember records the tracks the plan's adds listed, so later runs leave
// them out.
func (r *runner) remember(ctx context.Context, p *plan.Plan, planID int64) error {
	for _, o := range p.Ops {
		if o.Op != "add" {
			continue
		}
		if err := store.AddJobTracks(ctx, r.db, r.j.Name, o.Playlist, o.Tracks, planID); err != nil {
			return err
		}
	}
	return nil
}

// overLimit writes the plan for review, unless the previous run already
// wrote the same changes.
func (r *runner) overLimit(ctx context.Context, p *plan.Plan) error {
	r.res.Outcome = OverLimit
	r.res.Message = fmt.Sprintf("would add %d (limit %d) and remove %d (limit %d); nothing was applied",
		r.res.Added, r.j.Limits.Added(), r.res.Removed, r.j.Limits.Removed())
	r.res.Fix = "spindle job run " + r.j.Name + " --ignore-limits"
	if r.opts.DryRun || r.opts.ReviewDir == "" {
		return nil
	}
	last, err := store.LatestJobRun(ctx, r.db, r.j.Name)
	if err != nil {
		return err
	}
	if last != nil && last.Result == OverLimit && last.OpsHash == OpsHash(p) && last.ReviewFile != "" {
		if _, err := os.Stat(last.ReviewFile); err == nil {
			r.res.ReviewFile = last.ReviewFile
			return nil
		}
	}
	if err := os.MkdirAll(r.opts.ReviewDir, 0o700); err != nil {
		return err
	}
	path := filepath.Join(r.opts.ReviewDir, fmt.Sprintf("job-%s-%s.json", r.j.Name, r.opts.Now.Local().Format("20060102-1504")))
	data, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(path, append(data, '\n'), 0o600); err != nil {
		return err
	}
	r.res.ReviewFile = path
	return nil
}

// classify sorts an error into a skip (try again next time) or a failure.
func (r *runner) classify(err error) {
	r.res.Err = err
	r.res.Message = err.Error()
	var skip *skipError
	var rl *spotify.RateLimitError
	var se *plan.StateError
	var ip *plan.InvalidPlanError
	var ae *plan.ApplyError
	switch {
	case errors.As(err, &skip), errors.Is(err, context.Canceled):
		r.res.Outcome = Skipped
	case errors.As(err, &rl):
		r.res.Outcome = Skipped
		if !errors.As(err, &ae) {
			// Apply records its own; a check's is recorded here.
			syncer.RecordRateLimit(context.WithoutCancel(context.Background()), r.db, rl)
		}
	case errors.As(err, &se) && (errors.Is(se.Err, plan.ErrStaleRead) || errors.Is(se.Err, plan.ErrBackedOff)):
		r.res.Outcome = Skipped
	case errors.As(err, &ip):
		r.res.Outcome = Failed
		r.res.Problems = ip.Problems
		var msgs []string
		for _, p := range ip.Problems {
			msgs = append(msgs, p.Where()+": "+p.Message)
			if r.res.Fix == "" && p.Fix != "" {
				r.res.Fix = p.Fix
			}
		}
		r.res.Message = "the job's plan was refused: " + strings.Join(msgs, "; ")
	case errors.As(err, &se):
		r.res.Outcome = Failed
		r.res.Fix = se.Fix
	default:
		r.res.Outcome = Failed
	}
	// Fixes the plan package names for the job's plan point at plan
	// check/apply of a file that does not exist; the job's own run is the
	// way to retry.
	if strings.Contains(r.res.Fix, store.ShellQuote(r.file())) || r.res.Fix == "" && r.res.Outcome == Failed {
		r.res.Fix = "spindle job run " + r.j.Name
	}
}

// record keeps the outcome on the job, and in job_runs when it applied,
// stopped at its limits or failed.
func (r *runner) record(ctx context.Context) error {
	res := r.res
	ctx = context.WithoutCancel(ctx)
	if res.Outcome != Nothing {
		run := store.JobRun{Job: r.j.Name, Result: res.Outcome, PlanID: res.PlanID, Added: res.Added, Removed: res.Removed,
			Message: res.Message, ReviewFile: res.ReviewFile}
		if res.Plan != nil {
			run.OpsHash = OpsHash(res.Plan)
		}
		if _, err := store.InsertJobRun(ctx, r.db, run); err != nil {
			return err
		}
	}
	msg := res.Message
	if res.Outcome == Applied {
		msg = fmt.Sprintf("added %d, removed %d (plan %d)", res.Added, res.Removed, res.PlanID)
	}
	paused, err := store.FinishJobRun(ctx, r.db, r.j.Name, res.Outcome, msg, PauseAfter)
	res.Paused = paused
	return err
}
