package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/michaelyang12/spindle/internal/contract"
	"github.com/michaelyang12/spindle/internal/fsutil"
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
	steps []string
	// explicit: steps named with --only run even when not due.
	full, force, quiet, explicit, backup, skipIfLocked bool
	lookups                                            int
	lookupsSet                                         bool
}

// syncRun is what one sync run did, before it is reported.
type syncRun struct {
	started time.Time
	results []syncer.StepResult
	lookups *syncer.Lookups
	backup  *store.BackupResult
	// backupErr is a failed --backup (warning backup_failed).
	backupErr  error
	backupPath string
	skip       *syncRunSkip
	err        error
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
	var o syncOptions
	cmd := &cobra.Command{
		Use:   "sync",
		Short: "Copy your Spotify library into the local database",
		Long: `Syncs incrementally: saved items stop at the first one already stored,
playlists are re-read only when their snapshot changed, and top items are
captured only when their ranking moved. Plays are read every run (Spotify
keeps only the last 50); saved items and playlists at most every 12 hours and
top items every 20, unless named with --only or with --full. --full re-reads and rewrites everything and removes what Spotify no
longer lists.

Every requested step is reported as ok, error or skipped (not due, backed
off, its quota used up earlier in the run, or stopped by an earlier step).
sync exits 0 only when every step is ok or not due; otherwise it fails with
the code of the first step that did not run (exit 75 when all of them can
be retried later).

After Spotify rate-limits, sync refuses to call it again until the requested
time has passed (override with --force). A used-up quota pauses only the
steps reading from that quota bucket (playlists, library, plays, top, or
catalog for artist lookups); the rest still run.

--backup also copies the database to the backups directory once a day,
keeping the last 7; the scheduled job (spindle schedule install) uses it,
with --skip-if-locked so that a run overlapping another sync or a plan
apply exits 0 at once.

Steps: ` + strings.Join(syncer.Steps, ", ") + `.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			steps, err := syncer.ValidateSteps(only)
			if err != nil {
				return usageError(cmd, err)
			}
			if o.lookups < 0 {
				return usageError(cmd, errors.New("--artist-lookups must be 0 or more"))
			}
			o.steps, o.explicit, o.lookupsSet = steps, len(only) > 0, cmd.Flags().Changed("artist-lookups")
			if o.quiet {
				a.logStamp = time.Now().Format(time.RFC3339) + " "
				rotateLog(a.paths.LogFile(), maxLogBytes)
			}
			return a.sync(cmd.Context(), o)
		},
	}
	cmd.Flags().StringSliceVar(&only, "only", nil, "run only these steps ("+strings.Join(syncer.Steps, "|")+")")
	cmd.Flags().BoolVar(&o.full, "full", false, "re-read and rewrite everything instead of syncing incrementally")
	cmd.Flags().BoolVar(&o.force, "force", false, "call Spotify even if it recently asked spindle to back off")
	cmd.Flags().BoolVar(&o.backup, "backup", false, "also make today's database backup if it does not exist yet (keeps 7)")
	cmd.Flags().IntVar(&o.lookups, "artist-lookups", syncer.DefaultArtistLookups,
		"max GET /artists/{id} calls this run (0 to skip; setting it also forces lookups when Spotify seems to return no genres)")
	cmd.Flags().BoolVarP(&o.quiet, "quiet", "q", false, "print only timestamped warnings and errors, for the scheduled job's log")
	cmd.Flags().BoolVar(&o.skipIfLocked, "skip-if-locked", false, "exit 0 at once, with outcome none, when another sync or plan apply holds the lock")
	cmd.RegisterFlagCompletionFunc("only", func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
		return slices.Clone(syncer.Steps), cobra.ShellCompDirectiveNoFileComp
	})
	cmd.AddCommand(a.syncStatusCmd())
	return cmd
}

// sync runs one sync and reports it (G5).
func (a *app) sync(ctx context.Context, o syncOptions) error {
	run := &syncRun{started: a.clock()}
	unlock, err := a.takeSyncLock(ctx, lockWait, run.started)
	if errors.Is(err, fsutil.ErrLocked) {
		return a.syncLocked(ctx, run, o)
	}
	if err != nil {
		return err
	}
	defer unlock()
	// Without a Spotify login the run fails, but the daily backup of an
	// existing database still runs.
	client, clientErr := a.spotifyClient()
	var db *store.DB
	if clientErr != nil {
		db, _ = a.existingDB()
	} else if db, err = a.openDB(); err != nil {
		return err
	}
	var progress *syncProgress
	if !o.quiet && !a.jsonOut {
		progress = &syncProgress{w: a.stderr, s: a.errColor, live: isTerminal(a.stderr)}
	}
	if clientErr != nil {
		run.results = syncer.SkipAll(o.steps, syncer.Skip{Reason: contract.SkipStoppedAfterError,
			Code: a.classify(clientErr).Code, Err: clientErr})
		run.err = clientErr
		if db != nil {
			run.err = errors.Join(run.err, syncer.RecordResults(ctx, db, run.results))
		}
	} else {
		a.runSteps(ctx, db, client, progress, o, run)
	}
	if o.backup && db != nil {
		a.syncBackup(ctx, db, progress, run)
	}
	return a.reportSync(ctx, db, run, o)
}

// runSteps runs the steps with the syncer.
func (a *app) runSteps(ctx context.Context, db *store.DB, client *spotify.Client, progress *syncProgress, o syncOptions, run *syncRun) {
	if progress != nil {
		client.OnWait = func(d time.Duration, reason string) {
			fmt.Fprintf(progress, "%s %s; waiting %s\n", a.errColor.yellow("note:"), reason, d.Round(time.Second))
		}
	}
	s := &syncer.Syncer{
		DB: db, API: client, Full: o.full, Force: o.force, Explicit: o.explicit,
		ArtistLookups: o.lookups, ForceArtistLookups: o.lookupsSet,
		Describe: func(err error) contract.EmbeddedError { return a.classify(err).Embed() },
	}
	if progress != nil {
		s.Log, s.OnStart, s.OnDone = progress, progress.begin, progress.end
	}
	run.results, run.err = s.Run(ctx, o.steps)
	l := s.LookupStats()
	run.lookups = &l
}

// syncBackup makes today's backup; a failure is a warning (G5).
func (a *app) syncBackup(ctx context.Context, db *store.DB, progress *syncProgress, run *syncRun) {
	now := a.clock()
	res, err := db.Backup(ctx, a.paths.BackupDir(), now, backupsKept)
	if err != nil {
		run.backupErr, run.backupPath = err, store.BackupPath(a.paths.BackupDir(), now)
		return
	}
	run.backup = res
	if res.Made && progress != nil {
		fmt.Fprintf(progress, "%s %s\n", a.errColor.bold(pad("backup", 10, false)), res.Path)
	}
}

// syncLocked handles sync.lock held by another process: with
// --skip-if-locked the run is skipped and exits 0; otherwise it fails
// with locked, naming the holder.
func (a *app) syncLocked(ctx context.Context, run *syncRun, o syncOptions) error {
	holder := a.syncLockHolder()
	run.skip = &syncRunSkip{Reason: "locked", Holder: holder}
	db, _ := a.existingDB()
	if !o.skipIfLocked {
		run.err = syncLockedError("another spindle sync or plan apply is running (sync.lock)", holder)
		return a.reportSync(ctx, db, run, o)
	}
	if !a.jsonOut {
		who := ""
		if holder != nil {
			who = fmt.Sprintf(" (%s, pid %d)", holder.Command, holder.PID)
		}
		fmt.Fprintf(a.stderr, "%sskipped: another spindle sync or plan apply is running%s\n", a.logStamp, who)
		return nil
	}
	data, err := a.syncData(ctx, db, run)
	if err != nil {
		return err
	}
	return a.writeDoc("sync", data, nil)
}

// reportSync records the attempt and prints the run: the document, or with
// a failure the error whose partial it is.
func (a *app) reportSync(ctx context.Context, db *store.DB, run *syncRun, o syncOptions) error {
	data, err := a.syncData(ctx, db, run)
	if err != nil {
		return errors.Join(run.err, err)
	}
	if db != nil {
		attempt := syncer.LastAttempt{At: contract.Time(run.started), Outcome: data.Outcome}
		if run.err != nil {
			code := a.classify(run.err).Code
			attempt.ErrorCode = &code
		}
		if err := syncer.RecordAttempt(context.WithoutCancel(ctx), db, attempt); err != nil {
			run.err = errors.Join(run.err, err)
		}
	}
	if a.jsonOut {
		if run.err != nil {
			return a.writeResult("sync", data, run.err)
		}
		return a.writeDoc("sync", data, nil)
	}
	a.printSyncTail(data, run, o)
	return run.err
}
