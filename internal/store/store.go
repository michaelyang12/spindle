package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/michaelyang12/spindle/internal/match"
	"github.com/michaelyang12/spindle/internal/planfile"
	"golang.org/x/text/runes"
	"golang.org/x/text/transform"
	"golang.org/x/text/unicode/norm"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

//go:embed migrations/*.sql
var migrationFS embed.FS

func init() {
	// The match key functions of docs/contract/matching.md; the key columns'
	// triggers call them.
	for name, f := range map[string]func(string) string{
		"match_key": match.Key, "artist_key": match.ArtistKey, "edition_key": match.EditionKey, "root_key": match.RootKey,
	} {
		sqlite.MustRegisterDeterministicScalarFunction(name, 1, textFunc(f))
	}
	// The plan hash of docs/contract/inputs.md, for migrations that rehash
	// recorded plans; '' for a plan it cannot read.
	sqlite.MustRegisterDeterministicScalarFunction("plan_hash_v1", 1, textFunc(func(s string) string {
		return planfile.HashJSON([]byte(s))
	}))
	// fold lower-cases with Unicode rules and strips diacritics (SQLite's
	// lower and LIKE only fold ASCII), so "bjork" and "BJÖRK" match "Björk".
	sqlite.MustRegisterDeterministicScalarFunction("fold", 1, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
		switch v := args[0].(type) {
		case string:
			return Fold(v), nil
		case []byte:
			return Fold(string(v)), nil
		}
		return args[0], nil
	})
}

// textFunc adapts a string function to SQL: text in, text out; NULL and
// other types pass through.
func textFunc(f func(string) string) func(*sqlite.FunctionContext, []driver.Value) (driver.Value, error) {
	return func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
		switch v := args[0].(type) {
		case string:
			return f(v), nil
		case []byte:
			return f(string(v)), nil
		}
		return args[0], nil
	}
}

var stripMarks = runes.Remove(runes.In(unicode.Mn))

// Fold returns s lower-cased and without diacritics, for matching names.
func Fold(s string) string {
	out, _, err := transform.String(transform.Chain(norm.NFD, stripMarks, norm.NFC), s)
	if err != nil {
		out = s
	}
	return strings.ToLower(out)
}

// ErrNoDatabase means nothing has been synced yet.
var ErrNoDatabase = errors.New("no spindle database yet")

type DB struct {
	*sql.DB
	Path string
}

// BusyTimeoutMS is how long a write waits for another writer before
// SQLite reports busy.
const BusyTimeoutMS = 5000

func dsn(path, params string) string {
	u := url.URL{Scheme: "file", OmitHost: true, Path: filepath.ToSlash(path), RawQuery: params}
	return u.String()
}

// Open opens (creating if needed) the database for reading and writing and
// applies pending migrations. Write transactions start with BEGIN IMMEDIATE so
// two processes never deadlock upgrading a read lock; busy_timeout then makes
// a writer wait up to 5s for the other one.
func Open(path string) (*DB, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", dsn(path, "_pragma=foreign_keys(1)&_pragma=journal_mode(wal)&_pragma=busy_timeout(5000)&_txlock=immediate"))
	if err != nil {
		return nil, err
	}
	if err := pingRetry(db); err != nil {
		db.Close()
		return nil, err
	}
	if err := migrate(db); err != nil {
		db.Close()
		return nil, err
	}
	compact(db)
	return &DB{DB: db, Path: path}, nil
}

// compact runs VACUUM when a migration asked for it by setting the
// sync_state key compact.pending, after shrinking rows (0008 trims the raw
// columns): SQLite leaves the pages of shrunken rows sparse rather than free.
// It is best effort: while another spindle process holds the database, a
// later open tries again.
func compact(db *sql.DB) {
	var pending int
	if db.QueryRow(`SELECT count(*) FROM sync_state WHERE key = 'compact.pending'`).Scan(&pending) != nil || pending == 0 {
		return
	}
	if _, err := db.Exec(`VACUUM`); err != nil {
		return
	}
	db.Exec(`DELETE FROM sync_state WHERE key = 'compact.pending'`)
	db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`)
}

// pingRetry opens the first connection. Switching a brand-new file to WAL
// takes an exclusive lock and SQLite reports SQLITE_BUSY without consulting
// busy_timeout, so two processes creating the database at once retry here.
func pingRetry(db *sql.DB) error {
	var err error
	for range 50 {
		if err = db.Ping(); err == nil || !IsBusy(err) {
			return err
		}
		time.Sleep(100 * time.Millisecond)
	}
	return err
}

// IsBusy reports whether err is SQLITE_BUSY or SQLITE_LOCKED.
func IsBusy(err error) bool {
	var se *sqlite.Error
	if !errors.As(err, &se) {
		return false
	}
	code := se.Code() & 0xff
	return code == sqlite3.SQLITE_BUSY || code == sqlite3.SQLITE_LOCKED
}

// OpenReadOnly opens an existing database with a connection SQLite itself
// refuses to write through.
func OpenReadOnly(path string) (*sql.DB, error) {
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNoDatabase
	}
	db, err := sql.Open("sqlite", dsn(path, "mode=ro&_pragma=busy_timeout(5000)&_pragma=query_only(1)"))
	if err != nil {
		return nil, err
	}
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

type migration struct {
	version int
	name    string
	sql     string
}

func migrations() ([]migration, error) {
	entries, err := fs.ReadDir(migrationFS, "migrations")
	if err != nil {
		return nil, err
	}
	var out []migration
	for _, e := range entries {
		num, _, ok := strings.Cut(e.Name(), "_")
		v, err := strconv.Atoi(num)
		if !ok || err != nil {
			return nil, fmt.Errorf("bad migration file name %q", e.Name())
		}
		data, err := migrationFS.ReadFile("migrations/" + e.Name())
		if err != nil {
			return nil, err
		}
		out = append(out, migration{version: v, name: e.Name(), sql: string(data)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].version < out[j].version })
	for i, m := range out {
		if m.version != i+1 {
			return nil, fmt.Errorf("migrations must be numbered 1..n, found %s", m.name)
		}
	}
	return out, nil
}

// SchemaNewerError means a newer spindle migrated the database.
type SchemaNewerError struct{ DB, Supported int }

func (e *SchemaNewerError) Error() string {
	return fmt.Sprintf("database schema version %d is newer than this spindle (%d); upgrade spindle", e.DB, e.Supported)
}

// SchemaVersion is the newest schema version this binary knows: its number
// of migrations.
func SchemaVersion() int {
	ms, _ := migrations()
	return len(ms)
}

// ReadSchemaVersion reports the schema version of the database at path
// without creating or migrating it. It returns ErrNoDatabase when there is
// no database.
func ReadSchemaVersion(path string) (int, error) {
	db, err := OpenReadOnly(path)
	if err != nil {
		return 0, err
	}
	defer db.Close()
	var v int
	err = db.QueryRow(`PRAGMA user_version`).Scan(&v)
	return v, err
}

// migrate applies each pending migration in its own immediate transaction,
// re-reading user_version inside it so concurrent processes apply each one once.
func migrate(db *sql.DB) error {
	ms, err := migrations()
	if err != nil {
		return err
	}
	return migrateWith(context.Background(), db, ms)
}

func migrateWith(ctx context.Context, db *sql.DB, ms []migration) error {
	var current int
	if err := db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&current); err != nil {
		return err
	}
	if current > len(ms) {
		return &SchemaNewerError{DB: current, Supported: len(ms)}
	}
	for _, m := range ms[current:] {
		if err := applyMigration(ctx, db, m); err != nil {
			return fmt.Errorf("migration %s: %w", m.name, err)
		}
	}
	return nil
}

// applyMigration runs one migration with foreign keys off, as SQLite requires
// for table rebuilds (otherwise dropping the old table cascades into its
// children), and checks the keys before committing. foreign_keys cannot change
// inside a transaction, so it is switched on a dedicated connection.
func applyMigration(ctx context.Context, db *sql.DB, m migration) error {
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `PRAGMA foreign_keys = OFF`); err != nil {
		return err
	}
	migErr := runMigration(ctx, conn, m)
	if _, err := conn.ExecContext(context.Background(), `PRAGMA foreign_keys = ON`); err != nil {
		// Never hand a connection without foreign keys back to the pool.
		conn.Raw(func(any) error { return driver.ErrBadConn })
		return errors.Join(migErr, err)
	}
	return migErr
}

func runMigration(ctx context.Context, conn *sql.Conn, m migration) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var v int
	if err := tx.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&v); err != nil {
		return err
	}
	if v >= m.version {
		return nil
	}
	if _, err := tx.ExecContext(ctx, m.sql); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT "table", rowid, parent FROM pragma_foreign_key_check`)
	if err != nil {
		return err
	}
	var broken []string
	for rows.Next() && len(broken) < 5 {
		var table, parent string
		var rowid sql.NullInt64
		if err := rows.Scan(&table, &rowid, &parent); err != nil {
			rows.Close()
			return err
		}
		broken = append(broken, fmt.Sprintf("%s rowid %d -> %s", table, rowid.Int64, parent))
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if len(broken) > 0 {
		return fmt.Errorf("migration %04d_%s breaks foreign keys: %s", m.version, m.name, strings.Join(broken, "; "))
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf(`PRAGMA user_version = %d`, m.version)); err != nil {
		return err
	}
	return tx.Commit()
}

// Tx runs fn in a write transaction.
func (db *DB) Tx(ctx context.Context, fn func(tx *sql.Tx) error) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func Now() string { return time.Now().UTC().Format(time.RFC3339) }

type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

func (db *DB) GetState(ctx context.Context, key string) (string, error) {
	var v string
	err := db.QueryRowContext(ctx, `SELECT value FROM sync_state WHERE key = ?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return v, err
}

func SetState(ctx context.Context, q execer, key, value string) error {
	_, err := q.ExecContext(ctx, `INSERT INTO sync_state (key, value, updated_at) VALUES (?, ?, ?)
		ON CONFLICT (key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`, key, value, Now())
	return err
}
