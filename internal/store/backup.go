package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/michaelyang12/spindle/internal/contract"
)

const backupPrefix, backupSuffix = "spindle-", ".db"

type BackupResult struct {
	Path    string   `json:"path"`
	Made    bool     `json:"made"`
	Removed []string `json:"removed,omitempty"`
}

// Backup copies the database to dir/spindle-<local date>.db with VACUUM
// INTO, unless that day's backup already exists, and then deletes all but the
// newest keep backups.
func (db *DB) Backup(ctx context.Context, dir string, now time.Time, keep int) (*BackupResult, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	res := &BackupResult{Path: BackupPath(dir, now)}
	if _, err := os.Stat(res.Path); errors.Is(err, fs.ErrNotExist) {
		tmp := res.Path + ".tmp"
		os.Remove(tmp)
		if _, err := db.ExecContext(ctx, `VACUUM INTO ?`, tmp); err != nil {
			os.Remove(tmp)
			return nil, err
		}
		if err := finishBackup(ctx, tmp, res.Path); err != nil {
			os.Remove(tmp)
			return nil, err
		}
		res.Made = true
	} else if err != nil {
		return nil, err
	}
	all, err := Backups(dir)
	if err != nil {
		return nil, err
	}
	for len(all) > keep {
		if err := os.Remove(all[0]); err != nil {
			return nil, err
		}
		res.Removed = append(res.Removed, all[0])
		all = all[1:]
	}
	return res, nil
}

// BackupPath is where Backup writes the backup of now's local date.
func BackupPath(dir string, now time.Time) string {
	return filepath.Join(dir, backupPrefix+now.Format("2006-01-02")+backupSuffix)
}

// finishBackup checks the copy, makes it private and durable (SQLite does
// not sync VACUUM INTO output), and renames it into place.
func finishBackup(ctx context.Context, tmp, path string) error {
	check, err := sql.Open("sqlite", dsn(tmp, "mode=ro"))
	if err != nil {
		return err
	}
	var result string
	err = check.QueryRowContext(ctx, `PRAGMA quick_check`).Scan(&result)
	check.Close()
	if err != nil {
		return fmt.Errorf("checking backup: %w", err)
	}
	if result != "ok" {
		return fmt.Errorf("backup failed its integrity check: %s", result)
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		return err
	}
	if err := syncPath(tmp); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	return syncPath(filepath.Dir(path))
}

func syncPath(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

// BackupInfo describes the backup file at path: its date from the file
// name, when it was written (the file's modification time) and its size.
func BackupInfo(path string) (contract.Backup, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return contract.Backup{}, err
	}
	date := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(path), backupPrefix), backupSuffix)
	return contract.Backup{Path: path, Date: date, MadeAt: contract.TimeOrNull(fi.ModTime()), Bytes: fi.Size()}, nil
}

// ListBackups describes the backups in dir, newest first.
func ListBackups(dir string) ([]contract.Backup, error) {
	paths, err := Backups(dir)
	if err != nil {
		return nil, err
	}
	out := []contract.Backup{}
	for _, p := range slices.Backward(paths) {
		b, err := BackupInfo(p)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, nil
}

// Backups lists backup files in dir, oldest first.
func Backups(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		n := e.Name()
		if e.Type().IsRegular() && strings.HasPrefix(n, backupPrefix) && strings.HasSuffix(n, backupSuffix) {
			out = append(out, filepath.Join(dir, n))
		}
	}
	slices.Sort(out)
	return out, nil
}
