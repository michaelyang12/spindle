package cli

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/michaelyang12/spindle/internal/fsutil"
	"github.com/michaelyang12/spindle/internal/schedule"
	"github.com/michaelyang12/spindle/internal/spotify"
	"github.com/michaelyang12/spindle/internal/store"
	"github.com/michaelyang12/spindle/internal/syncer"
)

const (
	backupsKept = 7
	maxLogBytes = 1 << 20
)

// lockWait covers a sync status probe holding the lock for a moment.
var lockWait = 3 * time.Second

type syncOptions struct {
	// explicit: steps named with --only run even when not due.
	full, force, quiet, explicit bool
	lookups                      int
	// backup also makes today's database backup.
	backup bool
}

// syncRun is what syncLocked did: out is sync's JSON, err the run's error.
// client is nil when there is no usable Spotify login (clientErr says why).
type syncRun struct {
	out       map[string]any
	err       error
	db        *store.DB
	client    *spotify.Client
	clientErr error
	progress  *syncProgress
}

// syncLocked runs sync's steps, then the backup when asked, with the sync
// lock held. Without a Spotify login the run fails, but the daily backup of
// an existing database still runs. The error it returns means nothing ran.
func (a *app) syncLocked(cmd *cobra.Command, steps []string, o syncOptions) (*syncRun, error) {
	ctx := cmd.Context()
	run := &syncRun{out: map[string]any{"steps": []syncer.StepResult{}}}
	var err error
	run.client, run.clientErr = a.spotifyClient(ctx)
	if run.clientErr != nil {
		run.client = nil
		if run.db, err = a.existingDB(); err != nil {
			return nil, run.clientErr
		}
	} else if run.db, err = a.openDB(); err != nil {
		return nil, err
	}
	if !o.quiet && !a.jsonOut {
		run.progress = &syncProgress{w: a.stderr, s: a.errColor, live: isTerminal(a.stderr)}
	}
	run.err = run.clientErr
	if run.client != nil {
		run.err = a.runSync(cmd, run.db, run.client, steps, run.progress, run.out, o)
	}
	if o.backup {
		res, err := run.db.Backup(ctx, a.paths.BackupDir(), time.Now(), backupsKept)
		if err != nil {
			run.err = errors.Join(run.err, fmt.Errorf("backup: %w", err))
		} else {
			run.out["backup"] = res
			if res.Made && run.progress != nil {
				fmt.Fprintf(run.progress, "%s %s\n", a.errColor.bold(pad("backup", 10, false)), res.Path)
			}
		}
	}
	return run, nil
}

// runSync runs the steps, filling out["steps"]. While an app-wide back-off
// (a rate limit) lasts, unless forced, nothing runs and the back-off is
// returned as the error; a quota back-off only skips the steps reading from
// its bucket.
func (a *app) runSync(cmd *cobra.Command, db *store.DB, client *spotify.Client, steps []string, progress *syncProgress, out map[string]any, o syncOptions) error {
	ctx := cmd.Context()
	if b, ok, err := syncer.BackedOff(ctx, db); err != nil {
		return err
	} else if ok && !o.force {
		return &cliError{
			err:  fmt.Errorf("not calling Spotify until %s (%s)", b.Until.Local().Format("2006-01-02 15:04"), b.Reason),
			fix:  "spindle sync --force",
			note: "Spotify asked spindle to back off; --force ignores that and may spend more quota",
			code: exitRateLimit,
		}
	}
	if progress != nil {
		client.OnWait = func(d time.Duration, reason string) {
			fmt.Fprintf(progress, "%s %s; waiting %s\n", a.errColor.yellow("note:"), reason, d.Round(time.Second))
		}
	}
	s := &syncer.Syncer{
		DB:                 db,
		API:                client,
		Full:               o.full,
		Force:              o.force,
		Explicit:           o.explicit,
		ArtistLookups:      o.lookups,
		ForceArtistLookups: cmd.Flags().Changed("artist-lookups"),
	}
	if progress != nil {
		s.Log, s.OnStart, s.OnDone = progress, progress.begin, progress.end
	}
	results, runErr := s.Run(ctx, steps)
	out["steps"] = results
	if be := (*syncer.BackedOffError)(nil); errors.As(runErr, &be) {
		runErr = errors.Join(runErr, &cliError{err: errors.New("Spotify asked spindle to back off"), fix: "spindle sync --force",
			note: "--force ignores that and may spend more quota", code: exitRateLimit})
	}
	if o.quiet && !a.jsonOut {
		for _, r := range results {
			for _, w := range r.Warnings {
				fmt.Fprintf(a.stderr, "%s%s: warning: %s\n", a.logStamp, r.Step, w)
			}
		}
	}
	return runErr
}

// rotateLog moves the scheduled job's log aside once it passes max bytes.
// launchd reopens the path for every run, so the next run starts afresh.
func rotateLog(path string, max int64) {
	if fi, err := os.Stat(path); err == nil && fi.Size() > max {
		os.Rename(path, path+".1")
	}
}

func (a *app) syncCmd() *cobra.Command {
	var only []string
	var full, quiet, force, backup bool
	var lookups int
	cmd := &cobra.Command{
		Use:   "sync",
		Short: "Copy your Spotify library into the local database",
		Long: `Syncs incrementally: saved items stop at the first one already stored,
playlists are re-read only when their snapshot changed, and top items are
captured at most every 20 hours. Plays are read every run (Spotify keeps only
the last 50); saved items and playlists at most every 12 hours, unless named
with --only or with --full. --full re-reads and rewrites everything and removes what Spotify no
longer lists.

After Spotify rate-limits, sync refuses to call it again until the requested
time has passed (override with --force) and exits 75. A used-up quota pauses
only the steps reading from that quota bucket (playlists, library, plays,
top, or catalog for artist lookups); the rest still run.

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
			if lookups < 0 {
				return usageError(cmd, errors.New("--artist-lookups must be 0 or more"))
			}
			if quiet {
				a.logStamp = time.Now().Format(time.RFC3339) + " "
				rotateLog(a.paths.LogFile(), maxLogBytes)
			}
			unlock, err := fsutil.Lock(ctx, a.paths.SyncLock(), lockWait)
			if errors.Is(err, fsutil.ErrLocked) {
				if quiet {
					fmt.Fprintf(a.stderr, "%sskipped: another spindle sync is running\n", a.logStamp)
					return nil
				}
				return &cliError{err: errors.New("another spindle sync is running"), fix: "spindle sync status",
					note: "wait for the running sync to finish, then rerun", code: exitRateLimit}
			}
			if err != nil {
				return err
			}
			defer unlock()
			opts := syncOptions{full: full, force: force, quiet: quiet, explicit: len(only) > 0, lookups: lookups, backup: backup}
			run, err := a.syncLocked(cmd, steps, opts)
			if err != nil {
				return err
			}
			if a.jsonOut {
				if err := a.writeJSON(run.out); err != nil {
					return err
				}
			}
			return run.err
		},
	}
	cmd.Flags().StringSliceVar(&only, "only", nil, "run only these steps ("+strings.Join(syncer.Steps, "|")+")")
	cmd.Flags().BoolVar(&full, "full", false, "re-read and rewrite everything instead of syncing incrementally")
	cmd.Flags().BoolVar(&force, "force", false, "call Spotify even if it recently asked spindle to back off")
	cmd.Flags().BoolVar(&backup, "backup", false, "also make today's database backup if it does not exist yet (keeps 7)")
	cmd.Flags().IntVar(&lookups, "artist-lookups", syncer.DefaultArtistLookups,
		"max GET /artists/{id} calls this run (0 to skip; setting it also forces lookups when Spotify seems to return no genres)")
	cmd.Flags().BoolVarP(&quiet, "quiet", "q", false, "print only timestamped warnings and errors, for the scheduled job's log")
	cmd.RegisterFlagCompletionFunc("only", func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
		return slices.Clone(syncer.Steps), cobra.ShellCompDirectiveNoFileComp
	})
	cmd.AddCommand(a.syncStatusCmd())
	return cmd
}

type syncStatusJSON struct {
	*syncer.Status
	Account    string           `json:"account"`
	Database   string           `json:"database"`
	DBBytes    int64            `json:"db_bytes"`
	Backups    []string         `json:"backups"`
	LastBackup string           `json:"last_backup,omitempty"`
	Schedule   *schedule.Status `json:"schedule"`
	Running    bool             `json:"sync_running"`
	// PlayGaps are times plays may have been lost (50 or more between
	// syncs), newest last.
	PlayGaps []store.PlayGap `json:"play_gaps"`
	// LookupsPaused is set when Spotify seems to return no genres, so sync
	// no longer looks artists up unless --artist-lookups is passed.
	LookupsPaused bool `json:"artist_lookups_paused"`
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
			out := syncStatusJSON{Status: st, Account: a.account.Name, Database: db.Path, Backups: []string{}}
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
					st := l.Status()
					out.Schedule = &st
				}
			}
			if out.PlayGaps, err = store.PlayGaps(ctx, db); err != nil {
				return err
			}
			if out.LookupsPaused, err = db.GenresLookEmpty(ctx); err != nil {
				return err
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
					rows[i] = []string{s.Step, ago(r.FinishedAt), result, countsText(s.Step, r.Counts)}
				}
			}
			a.printTable([]string{"STEP", "LAST RUN", "RESULT", "COUNTS"}, rows)
			fmt.Fprintln(a.stdout)
			pending := ""
			switch {
			case st.ArtistsPending > 0 && out.LookupsPaused:
				pending = fmt.Sprintf("%d (lookups paused: Spotify returns no genres)", st.ArtistsPending)
			case st.ArtistsPending > 0:
				pending = fmt.Sprintf("%d (up to %d looked up per sync)", st.ArtistsPending, syncer.DefaultArtistLookups)
			}
			running, gaps := "", ""
			if out.Running {
				running = a.color.cyan("a sync is running now")
			}
			if n := len(out.PlayGaps); n > 0 {
				g := out.PlayGaps[n-1]
				gaps = a.color.yellow(fmt.Sprintf("%d recorded; latest between %s and %s", n, localTime(g.After), localTime(g.Before)))
			}
			var offs []string
			for _, b := range st.Backoffs {
				what := "everything"
				if b.Bucket != "" {
					what = b.Bucket
				}
				offs = append(offs, a.color.red(fmt.Sprintf("%s until %s: %s", what, localTime(b.Until.UTC().Format(time.RFC3339)), b.Reason)))
			}
			backoff := strings.Join(offs, "; ")
			if backoff != "" {
				backoff += a.color.dim(" (--force overrides)")
			}
			sched := ""
			if out.Schedule != nil {
				sched = out.Schedule.Summary()
			}
			a.printFields(
				"account", a.account.Name,
				"user", a.color.bold(st.User),
				"running", running,
				"back-off", backoff,
				"artists pending", pending,
				"last play", localTime(st.LastPlay),
				"plays lost", gaps,
				"top checked", localTime(st.TopCapturedAt),
				"database", db.Path+" "+a.color.dim("("+humanBytes(out.DBBytes)+")"),
				"last backup", out.LastBackup,
				"schedule", sched,
			)
			for _, s := range st.Steps {
				if s.LastRun != nil {
					for _, w := range s.LastRun.Warnings {
						a.warn("%s: %s", s.Step, w)
					}
				}
			}
			return nil
		},
	}
}

// localDate renders the local date of an RFC 3339 timestamp, or s itself
// when it does not parse.
func localDate(s string) string {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return s
	}
	return t.Local().Format("2006-01-02")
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
