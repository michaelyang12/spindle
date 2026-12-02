package cli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/michaelyang12/spindle/internal/fsutil"
	"github.com/michaelyang12/spindle/internal/schedule"
	"github.com/michaelyang12/spindle/internal/store"
	"github.com/michaelyang12/spindle/internal/syncer"
)

const backupsKept = 7

func (a *app) syncCmd() *cobra.Command {
	var only []string
	var full, quiet, force, backup bool
	var lookups int
	cmd := &cobra.Command{
		Use:   "sync",
		Short: "Copy your Spotify library into the local database",
		Long: `Syncs incrementally: saved items stop at the first one already stored,
playlists are re-read only when their snapshot changed, and top items are
captured at most every 20 hours. --full re-reads and rewrites everything and
removes what Spotify no longer lists.

After Spotify rate-limits or reports the quota used up, sync refuses to call
it again until the requested time has passed (override with --force).

--backup also copies the database to the backups directory once a day,
keeping the last 7; the scheduled job (spindle schedule install) uses it.

Steps: ` + strings.Join(syncer.Steps, ", ") + `.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			steps, err := syncer.ValidateSteps(only)
			if err != nil {
				return usageError(cmd, err)
			}
			unlock, err := fsutil.Lock(ctx, a.paths.SyncLock(), 0)
			if errors.Is(err, fsutil.ErrLocked) {
				return &cliError{err: errors.New("another spindle sync is running"), fix: "spindle sync status",
					note: "wait for the running sync to finish, then rerun", code: exitRateLimit}
			}
			if err != nil {
				return err
			}
			defer unlock()
			client, err := a.spotifyClient()
			if err != nil {
				return err
			}
			db, err := a.openDB()
			if err != nil {
				return err
			}
			var log io.Writer = a.stderr
			if quiet || a.jsonOut {
				log = nil
			}
			out := map[string]any{"steps": []syncer.StepResult{}}
			var runErr error
			if until, reason, err := syncer.RateLimitedUntil(ctx, db); err != nil {
				return err
			} else if !until.IsZero() && !force {
				runErr = &cliError{
					err:  fmt.Errorf("not calling Spotify until %s (%s)", until.Local().Format(time.RFC3339), reason),
					fix:  "spindle sync --force",
					note: "Spotify asked spindle to back off; --force ignores that and may spend more quota",
					code: exitRateLimit,
				}
			} else {
				if log != nil {
					client.OnWait = func(d time.Duration, reason string) {
						fmt.Fprintf(log, "%s; waiting %s\n", reason, d.Round(time.Second))
					}
				}
				s := &syncer.Syncer{
					DB:                 db,
					API:                client,
					Log:                log,
					Full:               full,
					ArtistLookups:      lookups,
					ForceArtistLookups: cmd.Flags().Changed("artist-lookups"),
				}
				var results []syncer.StepResult
				results, runErr = s.Run(ctx, steps)
				out["steps"] = results
				if quiet && !a.jsonOut {
					for _, r := range results {
						if r.Error != "" {
							fmt.Fprintf(a.stderr, "%s %s: %s\n", time.Now().Format(time.RFC3339), r.Step, r.Error)
						}
					}
				}
			}
			if backup {
				res, err := db.Backup(ctx, a.paths.BackupDir(), time.Now(), backupsKept)
				if err != nil {
					runErr = errors.Join(runErr, fmt.Errorf("backup: %w", err))
				} else {
					out["backup"] = res
					if res.Made && log != nil {
						fmt.Fprintf(log, "%-10s %s\n", "backup", res.Path)
					}
				}
			}
			if a.jsonOut {
				if err := a.writeJSON(out); err != nil {
					return err
				}
			}
			return runErr
		},
	}
	cmd.Flags().StringSliceVar(&only, "only", nil, "run only these steps ("+strings.Join(syncer.Steps, "|")+")")
	cmd.Flags().BoolVar(&full, "full", false, "re-read and rewrite everything instead of syncing incrementally")
	cmd.Flags().BoolVar(&force, "force", false, "call Spotify even if it recently asked spindle to back off")
	cmd.Flags().BoolVar(&backup, "backup", false, "also make today's database backup if it does not exist yet (keeps 7)")
	cmd.Flags().IntVar(&lookups, "artist-lookups", syncer.DefaultArtistLookups,
		"max GET /artists/{id} calls this run (0 to skip; setting it also forces lookups when Spotify seems to return no genres)")
	cmd.Flags().BoolVarP(&quiet, "quiet", "q", false, "print nothing unless a step fails")
	cmd.RegisterFlagCompletionFunc("only", func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
		return slices.Clone(syncer.Steps), cobra.ShellCompDirectiveNoFileComp
	})
	cmd.AddCommand(a.syncStatusCmd())
	return cmd
}

type syncStatusJSON struct {
	*syncer.Status
	Database   string   `json:"database"`
	DBBytes    int64    `json:"db_bytes"`
	Backups    []string `json:"backups"`
	LastBackup string   `json:"last_backup,omitempty"`
	Schedule   any      `json:"schedule"`
	Running    bool     `json:"sync_running"`
}

func (a *app) syncStatusCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show when each sync step last ran, what it did, and any back-off in force",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			db, err := a.existingDB()
			if err != nil {
				return err
			}
			st, err := syncer.ReadStatus(ctx, db)
			if err != nil {
				return err
			}
			out := syncStatusJSON{Status: st, Database: db.Path, Backups: []string{}}
			if fi, err := os.Stat(db.Path); err == nil {
				out.DBBytes = fi.Size()
			}
			if b, err := store.Backups(a.paths.BackupDir()); err == nil && len(b) > 0 {
				out.Backups = b
				out.LastBackup = b[len(b)-1]
			}
			if unlock, err := fsutil.Lock(ctx, a.paths.SyncLock(), 0); errors.Is(err, fsutil.ErrLocked) {
				out.Running = true
			} else if err == nil {
				unlock()
			}
			if a.goos == "darwin" {
				if l, err := a.launchd(); err == nil {
					out.Schedule = l.Status()
				}
			}
			if a.jsonOut {
				return a.writeJSON(out)
			}
			rows := make([][]string, len(st.Steps))
			for i, s := range st.Steps {
				rows[i] = []string{s.Step, "never", "", ""}
				if r := s.LastRun; r != nil {
					result := "ok"
					if r.Error != "" {
						result = "error: " + r.Error
					}
					rows[i] = []string{s.Step, ago(r.FinishedAt), result, stepSummary(r)}
				}
			}
			a.printTable([]string{"STEP", "LAST RUN", "RESULT", "COUNTS"}, rows)
			fmt.Fprintln(a.stdout)
			pending := ""
			if st.ArtistsPending > 0 {
				pending = fmt.Sprintf("%d (looked up over the next syncs)", st.ArtistsPending)
			}
			backoff := ""
			if st.RateLimitedUntil != "" {
				backoff = fmt.Sprintf("until %s: %s (spindle sync --force overrides)", localTime(st.RateLimitedUntil), st.RateLimitReason)
			}
			sched := ""
			if s, ok := out.Schedule.(schedule.Status); ok {
				sched = s.Summary()
			}
			a.printFields(
				"user", st.User,
				"running", map[bool]string{true: "a sync is running now"}[out.Running],
				"back-off", backoff,
				"artists pending", pending,
				"last play", localTime(st.LastPlay),
				"top captured", localTime(st.TopCapturedAt),
				"database", fmt.Sprintf("%s (%s)", db.Path, humanBytes(out.DBBytes)),
				"last backup", out.LastBackup,
				"schedule", sched,
			)
			for _, s := range st.Steps {
				if s.LastRun != nil {
					for _, w := range s.LastRun.Warnings {
						fmt.Fprintf(a.stdout, "warning (%s): %s\n", s.Step, w)
					}
				}
			}
			return nil
		},
	}
}

func stepSummary(r *syncer.StepResult) string {
	keys := make([]string, 0, len(r.Counts))
	for k, v := range r.Counts {
		if v != 0 {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = fmt.Sprintf("%s=%d", k, r.Counts[k])
	}
	return strings.Join(parts, " ")
}

// localTime renders an RFC 3339 timestamp in local time, or "" for "".
func localTime(s string) string {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return s
	}
	return t.Local().Format("2006-01-02 15:04")
}

func ago(s string) string {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return s
	}
	d := time.Since(t)
	var rel string
	switch {
	case d < time.Minute:
		rel = "just now"
	case d < time.Hour:
		rel = fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 48*time.Hour:
		rel = fmt.Sprintf("%dh ago", int(d.Hours()))
	default:
		rel = fmt.Sprintf("%dd ago", int(d.Hours()/24))
	}
	return t.Local().Format("2006-01-02 15:04") + " (" + rel + ")"
}

func humanBytes(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.0f KB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}
