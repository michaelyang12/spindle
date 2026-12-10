package cli

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/michaelyang12/spindle/internal/config"
	"github.com/michaelyang12/spindle/internal/fsutil"
	"github.com/michaelyang12/spindle/internal/store"
)

// errQuietSkip ends a scheduled run that found another one busy; it exits 0.
var errQuietSkip = errors.New("skipped")

// migrateLayout moves the files of spindle before accounts (the default
// account's, in the root directories) into accounts/default, before the
// command does anything else. It holds the root sync lock, which a
// scheduled run of an earlier version takes, while it moves.
func (a *app) migrateLayout(ctx context.Context, quiet bool) error {
	if !config.NeedsMigration(a.base) {
		return nil
	}
	unlock, err := fsutil.Lock(ctx, filepath.Join(a.base.DataDir, "sync.lock"), lockWait)
	if errors.Is(err, fsutil.ErrLocked) {
		if quiet {
			fmt.Fprintf(a.stderr, "%sskipped: another spindle sync is running; spindle moves its files into accounts/%s afterwards\n", a.logStamp, config.DefaultAccount)
			return errQuietSkip
		}
		return &cliError{err: errors.New("another spindle sync is running"), fix: "spindle account ls",
			note: "spindle moves its files into accounts/" + config.DefaultAccount + " once it finishes; rerun then", code: exitRateLimit}
	}
	if err != nil {
		return err
	}
	defer unlock()
	if !config.NeedsMigration(a.base) {
		return nil
	}
	// Scheduled runs installed before accounts name none: they keep
	// running this account. Saved first, so an interrupted move keeps it.
	acc, err := config.LoadAccounts(a.base)
	if err != nil {
		return err
	}
	if acc.Schedule == "" {
		acc.Schedule = config.DefaultAccount
		if err := config.SaveAccounts(a.base, acc); err != nil {
			return err
		}
	}
	moved, err := config.Migrate(a.base, func(db string) error { return a.rewriteLegacyPaths(ctx, db) })
	if conflict, ok := errors.AsType[*config.MoveConflictError](err); ok {
		return &cliError{err: fmt.Errorf("moving spindle's files into accounts/%s: %w", config.DefaultAccount, conflict),
			fix:  "mv " + shellQuote(conflict.From) + " " + shellQuote(conflict.From+".old"),
			note: "files are never overwritten; keep the one you want (the fix sets the old one aside, which is then left alone)",
			code: exitError}
	}
	if len(moved) > 0 {
		names := make([]string, len(moved))
		for i, m := range moved {
			names[i] = filepath.Base(m.From)
		}
		fmt.Fprintf(a.stderr, "%sspindle moved %s into the %s account (%s, %s)\n", a.logStamp, strings.Join(names, ", "),
			config.DefaultAccount, a.base.Account(config.DefaultAccount).DataDir, a.base.Account(config.DefaultAccount).ConfigDir)
	}
	return err
}

// rewriteLegacyPaths points paths stored in the database at the folders'
// new place.
func (a *app) rewriteLegacyPaths(ctx context.Context, path string) error {
	db, err := store.Open(path)
	if err != nil {
		return err
	}
	defer db.Close()
	for _, m := range config.LegacyMoves(a.base) {
		if _, err := store.RewritePaths(ctx, db, m.From, m.To); err != nil {
			return err
		}
	}
	return nil
}
