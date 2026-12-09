package cli

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/michaelyang12/spindle/internal/fsutil"
	"github.com/michaelyang12/spindle/internal/job"
	"github.com/michaelyang12/spindle/internal/spotify"
	"github.com/michaelyang12/spindle/internal/store"
	"github.com/michaelyang12/spindle/internal/syncer"
)

func (a *app) tickCmd() *cobra.Command {
	var quiet, backup bool
	cmd := &cobra.Command{
		Use:   "tick",
		Short: "What the scheduled job runs: sync, then every enabled job that is due",
		Long: `Runs spindle sync (as it would run on its own), then each enabled job that
is due, one after another under the same lock, so jobs always see what this
sync stored. A job still runs when the sync failed, as long as there is a
Spotify login; a job Spotify asked to wait is tried again next time. Job
applies older than 30 days are then pruned from plan log.

--quiet prints only timestamped warnings, errors and job changes, for the
scheduled job's log; --backup makes the daily database backup, as sync
--backup does.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			if quiet {
				a.logStamp = time.Now().Format(time.RFC3339) + " "
				rotateLog(a.paths.LogFile(), maxLogBytes)
			}
			unlock, err := fsutil.Lock(ctx, a.paths.SyncLock(), lockWait)
			if errors.Is(err, fsutil.ErrLocked) {
				if quiet {
					fmt.Fprintf(a.stderr, "%sskipped: another spindle sync, plan apply or job is running\n", a.logStamp)
					return nil
				}
				return &cliError{err: errors.New("another spindle sync, plan apply or job is running"), fix: "spindle sync status",
					note: "wait for it to finish, then rerun", code: exitRateLimit}
			}
			if err != nil {
				return err
			}
			defer unlock()
			steps, err := syncer.ValidateSteps(nil)
			if err != nil {
				return err
			}
			run, err := a.syncLocked(cmd, steps, syncOptions{quiet: quiet, backup: backup, lookups: syncer.DefaultArtistLookups})
			if err != nil {
				return err
			}
			results, jobsErr := a.runDueJobs(ctx, run.db, run.client, quiet)
			if _, err := store.PruneJobApplies(ctx, run.db, store.JobApplyRetention); err != nil {
				jobsErr = errors.Join(jobsErr, err)
			}
			if a.jsonOut {
				if err := a.writeJSON(map[string]any{"sync": run.out, "jobs": results}); err != nil {
					return err
				}
			} else if !quiet {
				a.printTickJobs(results)
			}
			if run.err != nil {
				return errors.Join(run.err, jobsErr)
			}
			return jobsErr
		},
	}
	cmd.Flags().BoolVarP(&quiet, "quiet", "q", false, "print only timestamped warnings, errors and job changes, for the scheduled job's log")
	cmd.Flags().BoolVar(&backup, "backup", false, "also make today's database backup if it does not exist yet (keeps 7)")
	return cmd
}

// runDueJobs runs each enabled job that is due, in name order. Without a
// Spotify login (client nil) none can run. The error lists failed jobs.
func (a *app) runDueJobs(ctx context.Context, db *store.DB, client *spotify.Client, quiet bool) ([]*job.Result, error) {
	rows, err := store.ListJobs(ctx, db)
	if err != nil {
		return nil, err
	}
	results := []*job.Result{}
	var failed []string
	now := time.Now()
	for _, row := range rows {
		if row.State != store.JobEnabled {
			continue
		}
		j, err := job.Load(&row)
		if err != nil {
			failed = append(failed, row.Name)
			fmt.Fprintf(a.stderr, "%sjob %s: %v\n", a.logStamp, row.Name, err)
			continue
		}
		if !j.Due(row.LastRunAt, now) {
			continue
		}
		if client == nil {
			// The sync error already says why.
			continue
		}
		if ctx.Err() != nil {
			break
		}
		res, err := job.Run(ctx, db, client, j, job.Options{ReviewDir: a.plansDir(), Now: now})
		if err != nil {
			// Recording the outcome failed; the other jobs still run.
			res.Warnings = append(res.Warnings, "the outcome was not recorded: "+err.Error())
			if res.Outcome != job.Failed {
				failed = append(failed, j.Name)
			}
		}
		results = append(results, res)
		if res.Outcome == job.Failed {
			failed = append(failed, j.Name)
		}
		if quiet && !a.jsonOut {
			a.logJob(res)
			a.logWarnings(res)
		}
	}
	if len(failed) > 0 {
		return results, &cliError{err: fmt.Errorf("%s failed: %s", plural(len(failed), "job", "jobs"), strings.Join(failed, ", ")),
			fix: "spindle job status " + failed[0]}
	}
	return results, nil
}

// logJob writes one line to the scheduled job's log for a run that did or
// tried something.
func (a *app) logJob(res *job.Result) {
	var line string
	switch res.Outcome {
	case job.Applied:
		line = fmt.Sprintf("added %d, removed %d (plan %d)", res.Added, res.Removed, res.PlanID)
	case job.OverLimit:
		line = "over its limits: " + res.Message
		if res.ReviewFile != "" {
			line += "; review " + res.ReviewFile
		}
	case job.Skipped:
		line = "skipped: " + res.Message
	case job.Failed:
		line = "failed: " + res.Message
		if res.Paused {
			line += fmt.Sprintf(" (paused after %d failed runs; spindle job enable %s resumes it)", job.PauseAfter, res.Job)
		}
	default:
		return
	}
	fmt.Fprintf(a.stderr, "%sjob %s: %s\n", a.logStamp, res.Job, oneLine(line))
}

// logWarnings writes a job run's warnings to the log.
func (a *app) logWarnings(res *job.Result) {
	for _, w := range res.Warnings {
		fmt.Fprintf(a.stderr, "%sjob %s: warning: %s\n", a.logStamp, res.Job, oneLine(w))
	}
}

// printTickJobs summarises the jobs a tick ran.
func (a *app) printTickJobs(results []*job.Result) {
	if len(results) == 0 {
		return
	}
	rows := make([][]string, len(results))
	for i, r := range results {
		detail := r.Message
		if r.Outcome == job.Applied {
			detail = fmt.Sprintf("added %d, removed %d (plan %d)", r.Added, r.Removed, r.PlanID)
		}
		rows[i] = []string{r.Job, r.Outcome, detail}
	}
	fmt.Fprintln(a.stdout)
	a.printTable([]string{"JOB", "RESULT", "DETAIL"}, rows)
}
