package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/michaelyang12/spindle/internal/fsutil"
	"github.com/michaelyang12/spindle/internal/job"
	"github.com/michaelyang12/spindle/internal/store"
)

const jobHelp = `A job file is JSON:

  {
    "name": "mesa-into-section",
    "description": "copy new tracks from mesa into section",
    "every": "12h",
    "limits": {"max_added": 100, "max_removed": 20},
    "params": {"mesa": "playlist:mesa"},
    "steps": [
      {"op": "add", "playlist": "section",
       "tracks": {"sql": "SELECT uri FROM playlist_current WHERE playlist_id = :mesa ORDER BY position"}}
    ]
  }

name: lower-case letters, digits, - and _.
every: a duration (at least 15m), or "sync" to run after every scheduled
  sync. The scheduled run (spindle tick, hourly) runs a job once that long
  has passed since its last run, so durations are rounded up to the hour.
limits: a run that would add or remove more tracks than these applies
  nothing and writes its plan to review instead (defaults: 100 added,
  20 removed).
params: bound to :name in the queries. "playlist:<name or ID>" (also
  track:, artist:, album:) becomes the ID when the job is added; other
  values are passed as given. :job is the job's name.
steps: plan ops whose tracks come from one read-only SQL query returning a
  uri column (see spindle schema; prefer the views playlist_current,
  current_tags, track_affinity). playlist is an ID, URI, URL or exact name;
  it must be managed (spindle playlist manage).
  add     puts in the tracks the playlist does not have (optional position;
          default the end). Tracks a job added once are never added again,
          so a track removed from the playlist by hand stays out.
  remove  takes out every copy of the tracks the playlist has.
  set     makes the playlist exactly the tracks, in order (episodes and
          local files in it are removed too); skipped when the query
          returns none.

Each run builds a plan from the queries as the last sync stored them, then
checks and applies it like spindle plan apply: it is logged (spindle plan
log, file job:<name>) and undoable (spindle undo). Applies of jobs are kept
30 days.`

func (a *app) jobCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "job",
		Short: "Scheduled jobs: playlist changes from a query, run after each scheduled sync",
		Long: `A job changes managed playlists on a schedule: each step is a plan op
whose tracks come from a SQL query. Add one with spindle job add (it shows
what a run would do now), then turn it on with spindle job enable. The
scheduled run (spindle tick) runs enabled jobs when due, right after its
sync.

` + jobHelp,
	}
	cmd.AddCommand(a.jobAddCmd(), a.jobStateCmd("enable"), a.jobStateCmd("disable"), a.jobRmCmd(), a.jobRunCmd(), a.jobStatusCmd())
	return cmd
}

// plansDir is where job runs over their limits write plans to review.
func (a *app) plansDir() string { return filepath.Join(a.paths.DataDir, "plans") }

func readJobFile(cmd *cobra.Command, file string) ([]byte, error) {
	var data []byte
	var err error
	if file == "-" {
		data, err = io.ReadAll(cmd.InOrStdin())
	} else {
		data, err = os.ReadFile(file)
	}
	if errors.Is(err, fs.ErrNotExist) {
		return nil, &cliError{err: err, fix: "spindle job add --help", note: "no such job file; the help shows the format", code: exitNotFound}
	}
	return data, err
}

// jobError turns job package errors into CLI errors with fixes.
func jobError(err error) error {
	var inv *job.InvalidError
	if !errors.As(err, &inv) {
		return err
	}
	probs := make([]problem, len(inv.Problems))
	for i, p := range inv.Problems {
		if p.Err != nil {
			probs[i] = newProblem(p.Where, p.Err)
			if probs[i].Fix == "" {
				probs[i].Fix = explain(p.Err, "spindle job add").Fix
			}
		} else {
			probs[i] = problem{Where: p.Where, Error: p.Message, Fix: p.Fix}
		}
	}
	return &batchError{msg: fmt.Sprintf("the job has %s; nothing was saved", plural(len(probs), "problem", "problems")), problems: probs,
		fix: "spindle job add --help", note: "fix the job file and add it again", code: exitUsage}
}

// getJob loads a stored job and its definition.
func (a *app) getJob(ctx context.Context, db *store.DB, name string) (*store.Job, *job.Job, error) {
	row, err := store.GetJob(ctx, db, name)
	if err != nil {
		return nil, nil, err
	}
	if row == nil {
		return nil, nil, &cliError{err: fmt.Errorf("no job named %q", name), fix: "spindle job status", code: exitNotFound}
	}
	j, err := job.Load(row)
	return row, j, err
}

// runError turns a run that failed or was skipped into a CLI error.
func runError(res *job.Result) error {
	switch res.Outcome {
	case job.Skipped:
		return &cliError{err: fmt.Errorf("job %s skipped: %s", res.Job, res.Message), fix: "spindle job run " + res.Job,
			note: "the job runs again at the next scheduled run; or rerun it later", code: exitRateLimit}
	case job.Failed:
		code := exitError
		if len(res.Problems) > 0 {
			code = exitUsage
		}
		if cause := explain(res.Err, "spindle job run"); cause.Code == exitAuth || cause.Code == exitRateLimit {
			code = cause.Code
		}
		return &cliError{err: fmt.Errorf("job %s failed: %s", res.Job, res.Message), fix: res.Fix, code: code}
	}
	return nil
}

func (a *app) jobAddCmd() *cobra.Command {
	var limit int
	cmd := &cobra.Command{
		Use:   "add <job.json>",
		Short: "Add (or update) a job, disabled, and show what running it now would change",
		Long: `Reads a job file, resolves its playlists and params to IDs, runs its
queries and checks the plan they make against Spotify (as spindle plan check
does; nothing is changed), then saves the job, disabled. spindle job enable
turns it on. Adding a job again with a changed definition disables it until
it is enabled again. - reads stdin.

` + jobHelp,
		Example: `  spindle job add ~/.local/share/spindle/accounts/default/jobs/mesa-into-section.json
  spindle job enable mesa-into-section`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			data, err := readJobFile(cmd, args[0])
			if err != nil {
				return err
			}
			parsed, err := job.Parse(data)
			if err != nil {
				return jobError(err)
			}
			db, err := a.existingDB()
			if err != nil {
				return err
			}
			j, err := job.Resolve(ctx, db, parsed)
			if err != nil {
				return jobError(err)
			}
			api, err := a.spotifyClient(ctx)
			if err != nil {
				return err
			}
			res, err := job.Run(ctx, db, api, j, job.Options{DryRun: true})
			if err != nil {
				return err
			}
			if err := runError(res); err != nil {
				return err
			}
			file := args[0]
			if file != "-" {
				if abs, err := filepath.Abs(file); err == nil {
					file = abs
				}
			}
			changed, err := store.SaveJob(ctx, db, store.Job{Name: j.Name, Source: string(data), Definition: j.Canonical(), Hash: j.Hash(), File: file})
			if err != nil {
				return err
			}
			row, _, err := a.getJob(ctx, db, j.Name)
			if err != nil {
				return err
			}
			if a.jsonOut {
				return a.writeJSON(map[string]any{"job": row, "changed": changed, "dry_run": res})
			}
			verb := "added"
			switch {
			case !changed:
				verb = "unchanged"
			case row.CreatedAt != row.UpdatedAt:
				verb = "updated"
			}
			fmt.Fprintf(a.stdout, "Job %s %s %s\n", a.color.bold(j.Name), verb, a.color.dim("("+row.State+")"))
			a.printJobSteps(ctx, db, j)
			fmt.Fprintln(a.stdout)
			a.printRunResult(res, limit, "Running it now")
			if row.State != store.JobEnabled {
				fmt.Fprintf(a.stdout, "\nOnce the user agrees, turn it on with: %s\n", a.color.command("spindle job enable "+j.Name))
			}
			return nil
		},
	}
	cmd.Flags().IntVar(&limit, "limit", defaultLimit, "most added or removed tracks to list per playlist (0 for all)")
	return cmd
}

// printJobSteps lists a job's schedule and steps with playlist names.
func (a *app) printJobSteps(ctx context.Context, db *store.DB, j *job.Job) {
	every := j.Every
	if j.Every == job.EverySync {
		every = "after every scheduled sync"
	}
	fmt.Fprintf(a.stdout, "  every %s; limits: %d added, %d removed per run\n", every, j.Limits.Added(), j.Limits.Removed())
	for i, s := range j.Steps {
		name := s.Playlist
		if info, err := store.GetPlaylistInfo(ctx, db, s.Playlist); err == nil {
			name = info.Name + " " + a.color.dim("("+s.Playlist+")")
		}
		fmt.Fprintf(a.stdout, "  step %d: %s %s\n", i+1, s.Op, name)
	}
}

// printRunResult describes a run; lead names a dry run ("Running it now").
func (a *app) printRunResult(res *job.Result, limit int, lead string) {
	s := a.color
	switch res.Outcome {
	case job.Nothing:
		fmt.Fprintf(a.stdout, "%s: nothing to do.\n", lead)
	case job.DryRun:
		fmt.Fprintf(a.stdout, "%s would add %d and remove %d:\n", lead, res.Added, res.Removed)
	case job.Applied:
		fmt.Fprintf(a.stdout, "%s: added %d, removed %d (plan %d).\n", s.green("Applied"), res.Added, res.Removed, res.PlanID)
	case job.OverLimit:
		fmt.Fprintf(a.stdout, "%s: %s.\n", s.yellow("Over its limits"), res.Message)
		if res.ReviewFile != "" {
			fmt.Fprintf(a.stdout, "The plan to review: %s\n", res.ReviewFile)
		}
	}
	if res.Resumed != 0 {
		fmt.Fprintf(a.stdout, "Finished the stopped apply %d first.\n", res.Resumed)
	}
	for _, w := range res.Warnings {
		a.warn("%s", w)
	}
	for _, st := range res.Steps {
		if st.Note != "" {
			a.warn("step %d: %s", st.Step, st.Note)
		}
	}
	if res.Check != nil && res.Outcome != job.Nothing {
		a.printChanges(res.Check, limit)
	}
	if res.Outcome == job.OverLimit {
		fmt.Fprintf(a.stdout, "To apply it anyway, once the user agrees: %s\n", s.command(res.Fix))
	}
	if res.PlanID != 0 {
		fmt.Fprintf(a.stdout, "Undo with: %s\n", s.command(fmt.Sprintf("spindle undo --plan %d -o undo.json", res.PlanID)))
	}
}

func (a *app) jobStateCmd(verb string) *cobra.Command {
	state, short := store.JobEnabled, "Turn a job on: the scheduled run runs it when due (also resumes a paused job)"
	if verb == "disable" {
		state, short = store.JobDisabled, "Turn a job off; it keeps its definition and history"
	}
	return &cobra.Command{
		Use:   verb + " <name>",
		Short: short,
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			db, err := a.existingDB()
			if err != nil {
				return err
			}
			row, j, err := a.getJob(ctx, db, args[0])
			if err != nil {
				return err
			}
			changed, err := store.SetJobState(ctx, db, row.Name, state)
			if err != nil {
				return err
			}
			if a.jsonOut {
				return a.writeJSON(map[string]any{"job": row.Name, "state": state, "changed": changed})
			}
			if !changed {
				fmt.Fprintf(a.stdout, "Job %s was already %s.\n", row.Name, state)
				return nil
			}
			fmt.Fprintf(a.stdout, "Job %s is now %s.\n", a.color.bold(row.Name), state)
			if state == store.JobEnabled {
				fmt.Fprintf(a.stdout, "It runs %s; check on it with: %s\n", nextRunText(j, row.LastRunAt), a.color.command("spindle job status "+row.Name))
			}
			return nil
		},
	}
}

// nextRunText says when an enabled job runs next.
func nextRunText(j *job.Job, lastRun string) string {
	next := j.NextRun(lastRun)
	if next.IsZero() || !next.After(time.Now()) {
		return "at the next scheduled run (spindle tick, hourly)"
	}
	return "at the first scheduled run after " + next.Local().Format("2006-01-02 15:04")
}

func (a *app) jobRmCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "rm <name>",
		Short: "Delete a job, its run history and the tracks it remembers (its applies stay in plan log)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			db, err := a.existingDB()
			if err != nil {
				return err
			}
			removed, err := store.DeleteJob(cmd.Context(), db, args[0])
			if err != nil {
				return err
			}
			if !removed {
				return &cliError{err: fmt.Errorf("no job named %q", args[0]), fix: "spindle job status", code: exitNotFound}
			}
			if a.jsonOut {
				return a.writeJSON(map[string]any{"job": args[0], "removed": true})
			}
			fmt.Fprintf(a.stdout, "Deleted job %s.\n", args[0])
			return nil
		},
	}
}

func (a *app) jobRunCmd() *cobra.Command {
	var dryRun, ignoreLimits bool
	var limit int
	cmd := &cobra.Command{
		Use:   "run <name>",
		Short: "Run a job now, enabled or not (--dry-run shows what it would change)",
		Long: `Runs a job once, as the scheduled run would: finishes an apply of the job
that stopped, builds the plan from its queries, checks it and applies it.
A run over the job's limits applies nothing and writes the plan to review;
--ignore-limits applies it anyway. --dry-run checks without applying.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			db, err := a.existingDB()
			if err != nil {
				return err
			}
			_, j, err := a.getJob(ctx, db, args[0])
			if err != nil {
				return err
			}
			api, err := a.spotifyClient(ctx)
			if err != nil {
				return err
			}
			if !dryRun {
				unlock, err := fsutil.Lock(ctx, a.paths.SyncLock(), lockWait)
				if errors.Is(err, fsutil.ErrLocked) {
					return &cliError{err: errors.New("a spindle sync, plan apply or job is running"), fix: "spindle job run " + j.Name,
						note: "wait for it to finish, then rerun", code: exitRateLimit}
				}
				if err != nil {
					return err
				}
				defer unlock()
			}
			res, err := job.Run(ctx, db, api, j, job.Options{DryRun: dryRun, IgnoreLimits: ignoreLimits, ReviewDir: a.plansDir()})
			if err != nil {
				return err
			}
			if a.jsonOut {
				if err := a.writeJSON(res); err != nil {
					return err
				}
				return runError(res)
			}
			if err := runError(res); err != nil {
				return err
			}
			lead := "Job " + j.Name
			a.printRunResult(res, limit, lead)
			if res.Paused {
				a.warn("job %s is paused after %d failed runs; spindle job enable %s resumes it", j.Name, job.PauseAfter, j.Name)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "check what the job would change without applying it")
	cmd.Flags().BoolVar(&ignoreLimits, "ignore-limits", false, "apply even when the run is over the job's limits")
	cmd.Flags().IntVar(&limit, "limit", defaultLimit, "most added or removed tracks to list per playlist (0 for all)")
	return cmd
}

// jobStatus is a job with its schedule, for listing.
type jobStatus struct {
	store.Job
	Every      string         `json:"every"`
	NextRun    string         `json:"next_run,omitempty"`
	Definition *job.Job       `json:"definition,omitempty"`
	Runs       []store.JobRun `json:"runs,omitempty"`
}

func (a *app) jobStatusCmd() *cobra.Command {
	var limit int
	cmd := &cobra.Command{
		Use:     "status [<name>]",
		Aliases: []string{"ls"},
		Short:   "List jobs and how their last runs went, or show one job's definition and runs",
		Args:    cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			db, err := a.existingDB()
			if err != nil {
				return err
			}
			if len(args) == 1 {
				return a.showJob(ctx, db, args[0], limit)
			}
			rows, err := store.ListJobs(ctx, db)
			if err != nil {
				return err
			}
			out := make([]jobStatus, 0, len(rows))
			table := make([][]string, 0, len(rows))
			for _, r := range rows {
				j, err := job.Load(&r)
				if err != nil {
					return err
				}
				st := jobStatus{Job: r, Every: j.Every}
				if next := j.NextRun(r.LastRunAt); !next.IsZero() {
					st.NextRun = next.UTC().Format(time.RFC3339)
				}
				out = append(out, st)
				next := "next run"
				switch {
				case r.State != store.JobEnabled:
					next = ""
				case st.NextRun != "":
					next = localTime(st.NextRun)
				}
				last := "never"
				if r.LastRunAt != "" {
					last = ago(r.LastRunAt)
				}
				table = append(table, []string{r.Name, r.State, j.Every, last, lastResult(r), next})
			}
			if a.jsonOut {
				return a.writeJSON(store.NewList(out, len(out), ""))
			}
			if len(rows) == 0 {
				fmt.Fprintf(a.stdout, "No jobs yet. Write a job file and add it with: %s\n", a.color.command("spindle job add <job.json>"))
				return nil
			}
			a.printTable([]string{"NAME", "STATE", "EVERY", "LAST RUN", "RESULT", "NEXT"}, table)
			return nil
		},
	}
	cmd.Flags().IntVar(&limit, "limit", 10, "most runs to list for one job (0 for all)")
	return cmd
}

func lastResult(r store.Job) string {
	switch {
	case r.LastResult == "":
		return ""
	case r.LastMessage == "":
		return r.LastResult
	}
	return r.LastResult + ": " + r.LastMessage
}

func (a *app) showJob(ctx context.Context, db *store.DB, name string, limit int) error {
	row, j, err := a.getJob(ctx, db, name)
	if err != nil {
		return err
	}
	runs, err := store.JobRuns(ctx, db, row.Name, limit)
	if err != nil {
		return err
	}
	st := jobStatus{Job: *row, Every: j.Every, Definition: j, Runs: runs}
	if next := j.NextRun(row.LastRunAt); !next.IsZero() {
		st.NextRun = next.UTC().Format(time.RFC3339)
	}
	if a.jsonOut {
		return a.writeJSON(st)
	}
	fmt.Fprintf(a.stdout, "Job %s %s\n", a.color.bold(row.Name), a.color.dim("("+row.State+")"))
	if j.Description != "" {
		fmt.Fprintf(a.stdout, "  %s\n", j.Description)
	}
	a.printJobSteps(ctx, db, j)
	last := "never"
	if row.LastRunAt != "" {
		last = ago(row.LastRunAt)
	}
	next := ""
	if row.State == store.JobEnabled {
		next = nextRunText(j, row.LastRunAt)
	}
	fmt.Fprintln(a.stdout)
	a.printFields("file", row.File, "last run", last, "result", lastResult(*row), "next run", next,
		"failures", map[bool]string{true: strconv.Itoa(row.Failures), false: ""}[row.Failures > 0])
	for i, s := range j.Steps {
		fmt.Fprintf(a.stdout, "\nstep %d query:\n  %s\n", i+1, strings.TrimSpace(s.Tracks.SQL))
	}
	if len(runs) > 0 {
		fmt.Fprintln(a.stdout)
		table := make([][]string, len(runs))
		for i, r := range runs {
			planID := ""
			if r.PlanID != 0 {
				planID = strconv.FormatInt(r.PlanID, 10)
			}
			detail := r.Message
			if r.ReviewFile != "" {
				detail = "review: " + r.ReviewFile
			}
			table[i] = []string{localTime(r.CreatedAt), r.Result, strconv.Itoa(r.Added), strconv.Itoa(r.Removed), planID, detail}
		}
		a.printTable([]string{"WHEN", "RESULT", "ADDED", "REMOVED", "PLAN", "DETAIL"}, table)
	}
	return nil
}
