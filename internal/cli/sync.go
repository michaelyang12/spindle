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
	"github.com/michaelyang12/spindle/internal/lastfm"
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
	lookups, tagLookups          int
	lastfm                       *lastfm.Client
}

// spotifySteps reports whether any step calls Spotify (all but tags).
func spotifySteps(steps []string) bool {
	return slices.ContainsFunc(steps, func(s string) bool { return s != "tags" })
}

// runSync runs the steps, filling out["steps"]. While an app-wide back-off
// (a rate limit) lasts, unless forced, only the Last.fm tags step runs and
// the back-off is returned as the error; a quota back-off only skips the
// steps reading from its bucket. client may be nil when only tags run.
func (a *app) runSync(cmd *cobra.Command, db *store.DB, client *spotify.Client, steps []string, progress *syncProgress, out map[string]any, o syncOptions) error {
	ctx := cmd.Context()
	var backoff error
	if b, ok, err := syncer.BackedOff(ctx, db); err != nil {
		return err
	} else if ok && !o.force && spotifySteps(steps) {
		backoff = &cliError{
			err:  fmt.Errorf("not calling Spotify until %s (%s)", b.Until.Local().Format("2006-01-02 15:04"), b.Reason),
			fix:  "spindle sync --force",
			note: "Spotify asked spindle to back off; --force ignores that and may spend more quota",
			code: exitRateLimit,
		}
		if !slices.Contains(steps, "tags") {
			return backoff
		}
		steps = []string{"tags"}
		client = nil
	}
	if progress != nil && client != nil {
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
		LastFM:             o.lastfm,
		TagLookups:         o.tagLookups,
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
	if backoff != nil {
		runErr = errors.Join(backoff, runErr)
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
	var lookups, tagLookups int
	cmd := &cobra.Command{
		Use:   "sync",
		Short: "Copy your Spotify library into the local database",
		Long: `Syncs incrementally: saved items stop at the first one already stored,
playlists are re-read only when their snapshot changed, and top items are
captured at most every 20 hours. Plays are read every run (Spotify keeps only
the last 50); saved items and playlists at most every 12 hours, unless named
with --only or with --full. The tags step looks up Last.fm tags for
artists and tracks not yet tagged (a few hundred per run; needs a Last.fm API
key). --full re-reads and rewrites everything and removes what Spotify no
longer lists.

After Spotify rate-limits, sync refuses to call it again until the requested
time has passed (override with --force); in the meantime only the Last.fm
tags step runs, and sync still exits 75. A used-up quota pauses only the
steps reading from that quota bucket (playlists, library, plays, top, or
catalog for artist lookups); the rest still run. The tags
step alone (--only tags) needs no Spotify login.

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
			if lookups < 0 || tagLookups < 0 {
				return usageError(cmd, errors.New("--artist-lookups and --tag-lookups must be 0 or more"))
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
			// Without a Spotify login the run fails, but the Last.fm tags
			// step and the daily backup of an existing database still run.
			var client *spotify.Client
			var clientErr error
			if spotifySteps(steps) {
				client, clientErr = a.spotifyClient()
			}
			lf, err := a.lastfmClient()
			if errors.Is(err, lastfm.ErrNoKey) && (len(only) == 0 || !slices.Contains(steps, "tags")) {
				lf, err = nil, nil
			}
			if err != nil {
				return err
			}
			var db *store.DB
			switch {
			case clientErr != nil:
				if db, err = a.existingDB(); err != nil {
					return clientErr
				}
			case client == nil:
				if db, err = a.existingDB(); err != nil {
					return err
				}
			default:
				if db, err = a.openDB(); err != nil {
					return err
				}
			}
			var progress *syncProgress
			if !quiet && !a.jsonOut {
				progress = &syncProgress{w: a.stderr, s: a.errColor, live: isTerminal(a.stderr)}
			}
			out := map[string]any{"steps": []syncer.StepResult{}}
			opts := syncOptions{full: full, force: force, quiet: quiet, explicit: len(only) > 0, lookups: lookups, lastfm: lf, tagLookups: tagLookups}
			runErr := clientErr
			switch {
			case clientErr == nil:
				runErr = a.runSync(cmd, db, client, steps, progress, out, opts)
			case lf != nil && slices.Contains(steps, "tags"):
				runErr = errors.Join(clientErr, a.runSync(cmd, db, nil, []string{"tags"}, progress, out, opts))
			}
			if backup {
				res, err := db.Backup(ctx, a.paths.BackupDir(), time.Now(), backupsKept)
				if err != nil {
					runErr = errors.Join(runErr, fmt.Errorf("backup: %w", err))
				} else {
					out["backup"] = res
					if res.Made && progress != nil {
						fmt.Fprintf(progress, "%s %s\n", a.errColor.bold(pad("backup", 10, false)), res.Path)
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
	cmd.Flags().IntVar(&tagLookups, "tag-lookups", syncer.DefaultTagLookups, "max Last.fm tag lookups this run (artists first, then tracks)")
	cmd.Flags().BoolVarP(&quiet, "quiet", "q", false, "print only timestamped warnings and errors, for the scheduled job's log")
	cmd.RegisterFlagCompletionFunc("only", func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
		return slices.Clone(syncer.Steps), cobra.ShellCompDirectiveNoFileComp
	})
	cmd.AddCommand(a.syncStatusCmd())
	return cmd
}

type syncStatusJSON struct {
	*syncer.Status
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
