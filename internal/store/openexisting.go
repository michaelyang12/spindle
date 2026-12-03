package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
)

// MigrationRequiredError means the database is older than this binary and
// needs spindle migrate (or spindle sync) before other commands use it.
type MigrationRequiredError struct{ DB, Supported int }

func (e *MigrationRequiredError) Error() string {
	return fmt.Sprintf("database schema version %d is older than this spindle (%d); run spindle migrate", e.DB, e.Supported)
}

// OpenExisting opens an existing database without creating, migrating or
// vacuuming it (guarantee G9). readOnly opens a connection SQLite refuses
// to write through. It fails with ErrNoDatabase when there is no database,
// MigrationRequiredError when it is older than this binary, and
// SchemaNewerError when it is newer.
func OpenExisting(path string, readOnly bool) (*DB, error) {
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNoDatabase
	}
	params := "_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_txlock=immediate"
	if readOnly {
		params = "mode=ro&_pragma=busy_timeout(5000)&_pragma=query_only(1)"
	}
	db, err := sql.Open("sqlite", dsn(path, params))
	if err != nil {
		return nil, err
	}
	if err := checkVersion(context.Background(), db); err != nil {
		db.Close()
		return nil, err
	}
	return &DB{DB: db, Path: path}, nil
}

func checkVersion(ctx context.Context, db *sql.DB) error {
	var v int
	if err := db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&v); err != nil {
		return err
	}
	switch supported := SchemaVersion(); {
	case v > supported:
		return &SchemaNewerError{DB: v, Supported: supported}
	case v < supported:
		return &MigrationRequiredError{DB: v, Supported: supported}
	}
	return nil
}

// Applied is one migration a Migrate run applied.
type Applied struct {
	Version int    `json:"version"`
	Name    string `json:"name"`
}

// MigrateResult is what Migrate did.
type MigrateResult struct {
	From, To int
	Applied  []Applied
}

// Migrate applies every pending migration to an existing database (never
// creating one) and compacts it if a migration asked for that.
func Migrate(ctx context.Context, path string) (MigrateResult, error) {
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		return MigrateResult{}, ErrNoDatabase
	}
	db, err := sql.Open("sqlite", dsn(path, "_pragma=foreign_keys(1)&_pragma=journal_mode(wal)&_pragma=busy_timeout(5000)&_txlock=immediate"))
	if err != nil {
		return MigrateResult{}, err
	}
	defer db.Close()
	if err := pingRetry(db); err != nil {
		return MigrateResult{}, err
	}
	ms, err := migrations()
	if err != nil {
		return MigrateResult{}, err
	}
	var out MigrateResult
	if err := db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&out.From); err != nil {
		return out, err
	}
	if err := migrateWith(ctx, db, ms); err != nil {
		return out, err
	}
	if err := db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&out.To); err != nil {
		return out, err
	}
	out.Applied = []Applied{}
	for _, m := range ms {
		if m.version > out.From && m.version <= out.To {
			name := strings.TrimSuffix(m.name, ".sql")
			_, name, _ = strings.Cut(name, "_")
			out.Applied = append(out.Applied, Applied{Version: m.version, Name: name})
		}
	}
	compact(db)
	return out, nil
}
