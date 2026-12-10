package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
)

// Before accounts, spindle kept one user's files directly in the root
// directories. Those files are the default account's; Migrate moves them
// into accounts/default.
var (
	// legacyDB is the database with its SQLite companions; they move
	// together and the database is never opened while they are apart.
	legacyDB = []string{"spindle.db-wal", "spindle.db-shm", "spindle.db-journal", "spindle.db"}
	// legacyDirs are spindle's folders in the data root. A folder whose
	// destination exists is merged entry by entry.
	legacyDirs = []string{"backups", "plans", "jobs"}
	// legacyLogs move when their destination is free and otherwise stay: a
	// job installed by an earlier version keeps appending to sync.log.
	legacyLogs = []string{"sync.log", "sync.log.1"}
)

const (
	legacyToken     = "token.json"
	legacyTokenLock = "token.json.lock"
)

// Move is one file or folder Migrate moved.
type Move struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// MoveConflictError means a file of the old layout and its destination both
// exist: spindle never overwrites, so a person has to decide.
type MoveConflictError struct {
	From, To string
}

func (e *MoveConflictError) Error() string {
	return fmt.Sprintf("cannot move %s: %s already exists", e.From, e.To)
}

// NeedsMigration reports whether the root directories hold the database,
// login or folders of the layout before accounts.
func NeedsMigration(base Paths) bool {
	var paths []string
	for _, n := range append(slices.Clone(legacyDB), legacyDirs...) {
		paths = append(paths, filepath.Join(base.DataDir, n))
	}
	paths = append(paths, filepath.Join(base.ConfigDir, legacyToken))
	for _, p := range paths {
		if _, err := os.Lstat(p); err == nil {
			return true
		}
	}
	return false
}

// LegacyMoves lists where each folder of the data root goes, for rewriting
// paths stored in the database.
func LegacyMoves(base Paths) []Move {
	dst := base.Account(DefaultAccount)
	var out []Move
	for _, d := range legacyDirs {
		out = append(out, Move{From: filepath.Join(base.DataDir, d), To: filepath.Join(dst.DataDir, d)})
	}
	return out
}

// Migrate moves the old layout's files into accounts/default, leaving
// files it does not know alone. The caller holds the root sync lock. It
// checks every destination before moving anything and refuses with a
// *MoveConflictError rather than overwrite. Moves are renames, each done
// or not, so an interrupted run is finished by the next. Once the database
// is in place, and before the folders move, rewrite (if set) is called
// with its path, so paths stored in it can follow the folders.
func Migrate(base Paths, rewrite func(db string) error) ([]Move, error) {
	dst := base.Account(DefaultAccount)
	type step struct {
		from, to string
		soft     bool // left in place when the destination exists
	}
	var dbSteps, rest []step
	for _, n := range legacyDB {
		dbSteps = append(dbSteps, step{from: filepath.Join(base.DataDir, n), to: filepath.Join(dst.DataDir, n)})
	}
	rest = append(rest,
		step{from: filepath.Join(base.ConfigDir, legacyToken), to: filepath.Join(dst.ConfigDir, legacyToken)},
		step{from: filepath.Join(base.ConfigDir, legacyTokenLock), to: filepath.Join(dst.ConfigDir, legacyTokenLock), soft: true},
	)
	for _, d := range legacyDirs {
		from, to := filepath.Join(base.DataDir, d), filepath.Join(dst.DataDir, d)
		if !exists(from) {
			continue
		}
		if !exists(to) {
			rest = append(rest, step{from: from, to: to})
			continue
		}
		entries, err := os.ReadDir(from)
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			rest = append(rest, step{from: filepath.Join(from, e.Name()), to: filepath.Join(to, e.Name())})
		}
	}
	for _, n := range legacyLogs {
		rest = append(rest, step{from: filepath.Join(base.DataDir, n), to: filepath.Join(dst.DataDir, n), soft: true})
	}
	for _, s := range append(slices.Clone(dbSteps), rest...) {
		if !s.soft && exists(s.from) && exists(s.to) {
			return nil, &MoveConflictError{From: s.from, To: s.to}
		}
	}

	var moved []Move
	run := func(steps []step) error {
		for _, s := range steps {
			if !exists(s.from) || exists(s.to) {
				continue
			}
			if err := os.MkdirAll(filepath.Dir(s.to), 0o700); err != nil {
				return err
			}
			if err := os.Rename(s.from, s.to); err != nil {
				return err
			}
			moved = append(moved, Move{From: s.from, To: s.to})
		}
		return nil
	}
	if err := run(dbSteps); err != nil {
		return moved, err
	}
	if rewrite != nil && exists(dst.DBFile()) {
		if err := rewrite(dst.DBFile()); err != nil {
			return moved, fmt.Errorf("updating paths in %s: %w", dst.DBFile(), err)
		}
	}
	if err := run(rest); err != nil {
		return moved, err
	}
	// Folders merged entry by entry are empty now.
	for _, d := range legacyDirs {
		from := filepath.Join(base.DataDir, d)
		if entries, err := os.ReadDir(from); err == nil && len(entries) == 0 {
			os.Remove(from)
		}
	}
	return moved, nil
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return !errors.Is(err, fs.ErrNotExist)
}
