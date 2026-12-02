package store

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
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
	res := &BackupResult{Path: filepath.Join(dir, backupPrefix+now.Format("2006-01-02")+backupSuffix)}
	if _, err := os.Stat(res.Path); errors.Is(err, fs.ErrNotExist) {
		tmp := res.Path + ".tmp"
		os.Remove(tmp)
		if _, err := db.ExecContext(ctx, `VACUUM INTO ?`, tmp); err != nil {
			os.Remove(tmp)
			return nil, err
		}
		if err := os.Chmod(tmp, 0o600); err != nil {
			return nil, err
		}
		if err := os.Rename(tmp, res.Path); err != nil {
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
