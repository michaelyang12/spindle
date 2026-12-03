package cli

import (
	"context"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/michaelyang12/spindle/internal/contract"
	"github.com/michaelyang12/spindle/internal/store"
	"github.com/michaelyang12/spindle/internal/syncer"
)

// syncStatusDoc is the data of urn:spindle:sync.status:2.
type syncStatusDoc struct {
	Account     *syncer.Account     `json:"account"`
	Steps       []syncStepState     `json:"steps"`
	LastAttempt *syncer.LastAttempt `json:"last_attempt"`
	Backoffs    []contract.Backoff  `json:"backoffs"`
	Lock        syncLockDoc         `json:"lock"`
	Policy      contract.SyncPolicy `json:"policy"`
	Schedule    syncScheduleSummary `json:"schedule"`
	Database    syncDatabase        `json:"database"`
	Backups     []contract.Backup   `json:"backups"`
	PlayGaps    []syncPlayGap       `json:"play_gaps"`
	freshness   *contract.Freshness
}

type syncStepState struct {
	Step    string                   `json:"step"`
	LastRun *contract.SyncStepResult `json:"last_run"`
}

type syncLockDoc struct {
	Held   bool                 `json:"held"`
	Holder *contract.LockHolder `json:"holder"`
}

type syncDatabase struct {
	Path             string `json:"path"`
	Bytes            int64  `json:"bytes"`
	SchemaVersion    int    `json:"schema_version"`
	SupportedVersion int    `json:"supported_version"`
}

type syncPlayGap struct {
	After      string `json:"after"`
	Before     string `json:"before"`
	DetectedAt string `json:"detected_at"`
}

// syncScheduleSummary is the scheduled job's state (ScheduleSummary).
type syncScheduleSummary struct {
	Platform        string           `json:"platform"`
	Mechanism       *string          `json:"mechanism"`
	Supported       bool             `json:"supported"`
	Installed       *bool            `json:"installed"`
	Loaded          *bool            `json:"loaded"`
	IntervalSeconds *int             `json:"interval_seconds"`
	LastRun         *syncScheduleRun `json:"last_run"`
	LogPath         string           `json:"log_path"`
}

type syncScheduleRun struct {
	State        *string `json:"state"`
	RunCount     *int    `json:"run_count"`
	LastExitCode *int    `json:"last_exit_code"`
}

func (a *app) syncStatusCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show what sync last did, how fresh each kind of data is, and what holds it back",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			db, err := a.existingDB()
			if err != nil {
				return err
			}
			d, err := a.syncStatus(cmd.Context(), db)
			if err != nil {
				return err
			}
			if a.jsonOut {
				return a.writeDoc("sync.status", d, d.freshness)
			}
			a.printSyncStatus(d)
			return nil
		},
	}
}

func (a *app) syncStatus(ctx context.Context, db *store.DB) (syncStatusDoc, error) {
	now := a.clock()
	d := syncStatusDoc{Steps: []syncStepState{}, Backoffs: []contract.Backoff{}, Policy: syncPolicy(),
		Schedule: a.syncSchedule(), Backups: []contract.Backup{}, PlayGaps: []syncPlayGap{}}
	var err error
	if d.Account, err = syncer.ReadAccount(ctx, db); err != nil {
		return d, err
	}
	runs, err := syncer.ReadStepResults(ctx, db)
	if err != nil {
		return d, err
	}
	for _, s := range syncer.Steps {
		d.Steps = append(d.Steps, syncStepState{Step: s, LastRun: runs[s]})
	}
	if d.LastAttempt, err = syncer.ReadAttempt(ctx, db); err != nil {
		return d, err
	}
	backoffs, err := store.ReadBackoffs(ctx, db, now)
	if err != nil {
		return d, err
	}
	for _, b := range backoffs {
		d.Backoffs = append(d.Backoffs, b.Contract())
	}
	d.Lock.Held, d.Lock.Holder = a.syncLockState()
	d.Database = syncDatabase{Path: db.Path, SupportedVersion: store.SchemaVersion()}
	if fi, err := os.Stat(db.Path); err == nil {
		d.Database.Bytes = fi.Size()
	}
	if err := db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&d.Database.SchemaVersion); err != nil {
		return d, err
	}
	if d.Backups, err = store.ListBackups(a.paths.BackupDir()); err != nil {
		return d, err
	}
	gaps, err := store.PlayGaps(ctx, db)
	if err != nil {
		return d, err
	}
	for _, g := range slices.Backward(gaps) {
		d.PlayGaps = append(d.PlayGaps, syncPlayGap{After: contract.StoredTime(g.After), Before: contract.StoredTime(g.Before),
			DetectedAt: contract.StoredTime(g.DetectedAt)})
	}
	d.freshness, err = store.Freshness(ctx, db, now)
	return d, err
}

// syncSchedule summarizes the scheduled job on every platform: launchd on
// macOS, which spindle can inspect; cron elsewhere on Unix, which it
// cannot.
func (a *app) syncSchedule() syncScheduleSummary {
	out := syncScheduleSummary{Platform: a.goos, LogPath: a.paths.LogFile()}
	switch a.goos {
	case "darwin":
	case "linux", "freebsd", "openbsd", "netbsd":
		m := "cron"
		out.Mechanism = &m
		return out
	default:
		return out
	}
	m := "launchd"
	f := false
	out.Mechanism, out.Supported, out.Installed, out.Loaded = &m, true, &f, &f
	l, err := a.launchd()
	if err != nil {
		return out
	}
	st := l.Status()
	out.Installed, out.Loaded = &st.Installed, &st.Loaded
	if !st.Loaded {
		return out
	}
	if n := leadingInt(st.RunInterval); n != nil && *n > 0 {
		out.IntervalSeconds = n
	}
	run := &syncScheduleRun{RunCount: leadingInt(st.Runs), LastExitCode: leadingInt(st.LastExitCode)}
	if st.State != "" {
		state := st.State
		run.State = &state
	}
	out.LastRun = run
	return out
}

// leadingInt parses the number launchctl prints first ("3600 seconds",
// "12"); nil when there is none ("(never exited)").
func leadingInt(s string) *int {
	f := strings.Fields(s)
	if len(f) == 0 {
		return nil
	}
	n, err := strconv.Atoi(f[0])
	if err != nil {
		return nil
	}
	return &n
}
