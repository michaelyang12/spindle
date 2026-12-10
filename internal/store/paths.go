package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"unicode/utf8"
)

// storedPaths are the columns holding absolute file paths: plan files (for
// plan log and its resume hint), job files, and the plans a job run over
// its limits wrote for review (reused while the plan stays the same).
var storedPaths = []struct{ table, column string }{
	{"plan_log", "file"},
	{"jobs", "file"},
	{"job_runs", "review_file"},
}

// RewritePaths makes stored paths inside folder from point into folder to,
// after the folder moved. Paths elsewhere are left alone; running it again
// changes nothing. SQLite's substr counts characters, hence the rune counts.
func RewritePaths(ctx context.Context, db *DB, from, to string) (int64, error) {
	from, to = filepath.Clean(from), filepath.Clean(to)
	prefix := from + string(filepath.Separator)
	var n int64
	err := db.Tx(ctx, func(tx *sql.Tx) error {
		for _, c := range storedPaths {
			res, err := tx.ExecContext(ctx, `UPDATE `+c.table+` SET `+c.column+` = ? || substr(`+c.column+`, ?)
				WHERE `+c.column+` = ? OR substr(`+c.column+`, 1, ?) = ?`,
				to, utf8.RuneCountInString(from)+1, from, utf8.RuneCountInString(prefix), prefix)
			if err != nil {
				return err
			}
			k, err := res.RowsAffected()
			if err != nil {
				return err
			}
			n += k
		}
		return nil
	})
	return n, err
}
