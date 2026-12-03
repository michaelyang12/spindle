package cli

import (
	"errors"
	"fmt"

	"github.com/spf13/cobra"

	"github.com/michaelyang12/spindle/internal/fsutil"
	"github.com/michaelyang12/spindle/internal/store"
)

// migrateData is urn:spindle:migrate:2's data.
type migrateData struct {
	Outcome          string          `json:"outcome"`
	Path             string          `json:"path"`
	FromVersion      *int            `json:"from_version"`
	ToVersion        *int            `json:"to_version"`
	SupportedVersion int             `json:"supported_version"`
	Applied          []store.Applied `json:"applied"`
}

func (a *app) migrateCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "migrate",
		Short: "Upgrade the database to this spindle's schema (older spindles then refuse it)",
		Long: `Applies the migrations a database made by an older spindle needs. Other
commands refuse an older database with db_migration_required until migrate
or sync runs. Migrating is one-way: an older spindle (and a scheduled job
running one) refuses the database afterwards, so ask before running it.
It never creates a database: with none it reports outcome no_database.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			path := a.paths.DBFile()
			data := migrateData{Outcome: "no_database", Path: path, SupportedVersion: store.SchemaVersion(), Applied: []store.Applied{}}
			unlock, err := a.takeSyncLock(ctx, lockWait, a.clock())
			if errors.Is(err, fsutil.ErrLocked) {
				return syncLockedError("a spindle sync or plan apply is running", a.syncLockHolder())
			}
			if err != nil {
				return err
			}
			defer unlock()
			res, err := store.Migrate(ctx, path)
			switch {
			case errors.Is(err, store.ErrNoDatabase):
			case err != nil:
				return err
			default:
				data.FromVersion, data.ToVersion, data.Applied = &res.From, &res.To, res.Applied
				data.Outcome = "migrated"
				if len(res.Applied) == 0 {
					data.Outcome = "up_to_date"
				}
			}
			if a.jsonOut {
				return a.writeDoc("migrate", data, nil)
			}
			switch data.Outcome {
			case "no_database":
				fmt.Fprintf(a.stdout, "no database at %s; spindle sync creates it\n", path)
			case "up_to_date":
				fmt.Fprintf(a.stdout, "database is up to date (schema version %d)\n", res.To)
			default:
				fmt.Fprintf(a.stdout, "migrated the database from schema version %d to %d (%s)\n",
					res.From, res.To, plural(len(res.Applied), "migration", "migrations"))
			}
			return nil
		},
	}
}
