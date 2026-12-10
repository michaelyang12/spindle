package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/michaelyang12/spindle/internal/config"
	"github.com/michaelyang12/spindle/internal/fsutil"
	"github.com/michaelyang12/spindle/internal/schedule"
	"github.com/michaelyang12/spindle/internal/store"
)

// renameSchedule is what renaming did about the account's scheduled job.
type renameSchedule struct {
	// Reinstalled is the launchd job moved to the new name (macOS).
	Reinstalled string `json:"reinstalled,omitempty"`
	// OldMarker and NewLine describe the crontab change; Fix makes it when
	// the old line is there (Linux).
	OldMarker string `json:"old_cron_marker,omitempty"`
	NewLine   string `json:"new_cron_line,omitempty"`
	Fix       string `json:"fix,omitempty"`
	// Legacy is set when a job of a spindle before accounts runs this
	// account: it follows the new name on its own.
	Legacy bool `json:"legacy_job_follows,omitempty"`
}

type renameResult struct {
	From  string        `json:"from"`
	To    string        `json:"to"`
	Moved []config.Move `json:"moved"`
	// Saved and Scheduled report that account.json now names the new name.
	Saved     bool           `json:"saved"`
	Scheduled bool           `json:"schedule_account"`
	Paths     int64          `json:"paths_updated"`
	Schedule  renameSchedule `json:"schedule"`
}

func (a *app) accountRenameCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "rename <old> <new>",
		Short: "Rename an account: its folders, saved choice and scheduled job",
		Long: `Moves the account's config and data folders to the new name under its sync
lock, and updates account.json and the file paths stored in its database.
On macOS an installed launchd job is reinstalled under the new name; on
Linux spindle cannot edit the crontab, so it prints the command that
replaces the old line. Refuses when the new name is taken.`,
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			res, err := a.renameAccount(cmd.Context(), args[0], args[1])
			if err != nil {
				if _, ok := errors.AsType[*cliError](err); !ok && res == nil {
					return usageError(cmd, err)
				}
				return err
			}
			if a.jsonOut {
				return a.writeJSON(res)
			}
			fmt.Fprintf(a.stdout, "Renamed account %s to %s.\n", res.From, a.color.bold(res.To))
			for _, m := range res.Moved {
				a.printFields("moved", m.From+" -> "+m.To)
			}
			s := res.Schedule
			switch {
			case s.Reinstalled != "":
				a.printFields("schedule", "reinstalled as "+s.Reinstalled)
			case s.Fix != "":
				fmt.Fprintf(a.stdout, "If you installed its cron line, replace it (the command does nothing otherwise):\n  %s\n", a.color.command(s.Fix))
			}
			if s.Legacy {
				a.printFields("schedule", "the job installed before accounts now runs "+res.To)
			}
			return nil
		},
	}
}

// renameAccount moves account from to to. A nil result with an error means
// the names were wrong.
func (a *app) renameAccount(ctx context.Context, from, to string) (*renameResult, error) {
	for _, n := range []string{from, to} {
		if err := config.ValidAccountName(n); err != nil {
			return nil, err
		}
	}
	if !config.AccountExists(a.base, from) {
		return nil, &cliError{err: fmt.Errorf("no account %s", from), fix: "spindle account ls", code: exitNotFound}
	}
	if from == to || config.AccountExists(a.base, to) {
		return nil, &cliError{err: fmt.Errorf("account %s already exists", to), fix: "spindle account ls",
			note: "pick another name; spindle never merges accounts", code: exitUsage}
	}
	src, dst := a.base.Account(from), a.base.Account(to)
	unlock, err := fsutil.Lock(ctx, src.SyncLock(), lockWait)
	if errors.Is(err, fsutil.ErrLocked) {
		return &renameResult{}, &cliError{err: fmt.Errorf("account %s is busy (a sync, plan apply or job is running)", from),
			fix: "spindle account rename " + from + " " + to, note: "wait for it to finish, then rerun", code: exitRateLimit}
	}
	if err != nil {
		return &renameResult{}, err
	}
	defer unlock()

	res := &renameResult{From: from, To: to, Moved: []config.Move{}}
	// On macOS the old job comes down first, so it cannot start a run of
	// the old name midway.
	var job *schedule.Job
	if a.goos == "darwin" {
		l, err := a.launchdFor(from)
		if err != nil {
			return res, err
		}
		if _, err := os.Stat(l.PlistPath()); err == nil {
			j, err := schedule.ReadJob(l.PlistPath())
			if err != nil {
				return res, &cliError{err: err, fix: "spindle schedule uninstall --account " + from,
					note: "spindle could not read the account's launchd job to move it; remove it, rename, then spindle schedule install --account " + to}
			}
			if _, err := l.Uninstall(); err != nil {
				return res, err
			}
			job = &j
		}
	}
	for _, pair := range [][2]string{{src.ConfigDir, dst.ConfigDir}, {src.DataDir, dst.DataDir}} {
		if _, err := os.Stat(pair[0]); err != nil {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(pair[1]), 0o700); err != nil {
			return res, err
		}
		if err := os.Rename(pair[0], pair[1]); err != nil {
			return res, err
		}
		res.Moved = append(res.Moved, config.Move{From: pair[0], To: pair[1]})
	}
	if _, err := os.Stat(dst.DBFile()); err == nil {
		db, err := store.Open(dst.DBFile())
		if err != nil {
			return res, err
		}
		res.Paths, err = store.RewritePaths(ctx, db, src.DataDir, dst.DataDir)
		db.Close()
		if err != nil {
			return res, err
		}
	}
	saved, err := config.LoadAccounts(a.base)
	if err != nil {
		return res, err
	}
	if saved.Current == from {
		saved.Current, res.Saved = to, true
	}
	if saved.Schedule == from {
		saved.Schedule, res.Scheduled, res.Schedule.Legacy = to, true, true
	}
	if res.Saved || res.Scheduled {
		if err := config.SaveAccounts(a.base, saved); err != nil {
			return res, err
		}
	}
	return res, a.renameJob(res, job, src, dst)
}

// renameJob installs the account's launchd job (taken down before the move)
// under the new name, or on Linux describes the crontab change.
func (a *app) renameJob(res *renameResult, job *schedule.Job, src, dst config.Paths) error {
	if a.goos != "darwin" {
		line, err := a.cronLineFor(res.To, dst)
		if err != nil {
			return nil // no usable binary to schedule; nothing to say
		}
		marker := " " + strings.Join(scheduledArgs(res.From), " ")
		res.Schedule.OldMarker, res.Schedule.NewLine = marker, line
		res.Schedule.Fix = "crontab -l 2>/dev/null | grep -qF -e " + shellQuote(marker) +
			" && (crontab -l | grep -vF -e " + shellQuote(marker) + "; echo " + shellQuote(line) + ") | crontab -"
		return nil
	}
	if job == nil {
		return nil
	}
	j := *job
	j.Label = ""
	j.Args = slices.Clone(j.Args)
	for i := 0; i+1 < len(j.Args); i++ {
		if j.Args[i] == "--account" && j.Args[i+1] == res.From {
			j.Args[i+1] = res.To
		}
	}
	if rel, err := filepath.Rel(src.DataDir, j.LogPath); err == nil && !strings.HasPrefix(rel, "..") {
		j.LogPath = filepath.Join(dst.DataDir, rel)
	}
	l, err := a.launchdFor(res.To)
	if err == nil {
		err = l.Install(j)
	}
	if err != nil {
		return &cliError{err: fmt.Errorf("account renamed, but its launchd job was not reinstalled: %w", err),
			fix: "spindle schedule install --account " + res.To}
	}
	res.Schedule.Reinstalled = schedule.LabelFor(res.To)
	return nil
}
