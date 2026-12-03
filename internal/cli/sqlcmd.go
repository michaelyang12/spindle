package cli

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
	"modernc.org/sqlite"

	"github.com/michaelyang12/spindle/internal/contract"
	"github.com/michaelyang12/spindle/internal/store"
)

const sqlHint = "Add WHERE or LIMIT to the query, or pass --limit N (0 for all) or --offset N."

func (a *app) sqlCmd() *cobra.Command {
	var limit, offset int
	var raw bool
	cmd := &cobra.Command{
		Use:   `sql "<query>"`,
		Short: "Run one read-only SQL query against the database",
		Long: `Runs a single SELECT, WITH, VALUES or EXPLAIN statement on a read-only
connection. See the tables with: spindle schema

Tables and JSON show 20 rows unless --limit is given, or the query ends in
its own LIMIT, which is then the only cap. --offset skips rows of the
result; spindle adds no ordering, so page with an ORDER BY that is total.

--raw prints every row (no header, footer or row limit unless --limit is
given), columns separated by tabs, for piping into commands that read
stdin, such as spindle tag add - and spindle resolve -.`,
		Example: `  spindle sql "SELECT name FROM tracks ORDER BY fetched_at DESC LIMIT 5"
  spindle sql --raw "SELECT 'track:' || track_id FROM saved_tracks LIMIT 50" | spindle tag add - focus --reason "..."`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			query := args[0]
			if err := checkReadOnlyQuery(query); err != nil {
				return &cliError{err: err, code: contract.InvalidQuery, details: map[string]any{"sqlite_error": nil},
					fix: "spindle sql --help", note: "sql runs one SELECT, WITH, VALUES or EXPLAIN statement"}
			}
			// The query's own LIMIT replaces the default cap, not one asked for.
			queryCaps := !cmd.Flags().Changed("limit") && endsInLimit(query)
			if queryCaps || raw && !cmd.Flags().Changed("limit") {
				limit = 0
			}
			if _, err := a.existingDB(); err != nil {
				return err
			}
			a.close()
			db, err := store.OpenReadOnly(a.paths.DBFile())
			if err != nil {
				return err
			}
			defer db.Close()
			page := sqlPage{offset: offset, limit: limit}
			switch {
			case raw:
				_, _, err := runSQL(cmd.Context(), db, query, page, func(vals []any) {
					fmt.Fprintln(a.stdout, rawLine(vals))
				})
				return err
			case a.jsonOut:
				var items [][]any
				cols, total, err := runSQL(cmd.Context(), db, query, page, func(vals []any) {
					row := make([]any, len(vals))
					for i, v := range vals {
						row[i] = contract.SQLValue(v)
					}
					items = append(items, row)
				})
				if err != nil {
					return err
				}
				rows := contract.NewList(items, total, limit, offset, []string{})
				if queryCaps {
					rows.Limit = nil
				}
				return a.writeDoc("sql", contract.SQLResult{Columns: sqlColumns(cols), Rows: rows}, nil)
			}
			var table [][]string
			cols, total, err := runSQL(cmd.Context(), db, query, page, func(vals []any) {
				row := make([]string, len(vals))
				for i, v := range vals {
					row[i] = cell(v)
				}
				table = append(table, row)
			})
			if err != nil {
				return err
			}
			names := make([]string, len(cols))
			for i, c := range cols {
				names[i] = c.Name()
			}
			a.printRows(names, table, total, sqlHint)
			return nil
		},
	}
	addPageFlags(cmd, &limit, &offset, defaultLimit)
	cmd.Flags().BoolVar(&raw, "raw", false, "print rows as tab-separated lines with no header, footer or default limit")
	cmd.PreRunE = func(cmd *cobra.Command, _ []string) error {
		if raw && a.jsonOut {
			return usageError(cmd, errors.New("--raw and --json are separate formats; pick one"))
		}
		return checkPage(cmd, limit, offset)
	}
	return cmd
}

// sqlPage is the part of a query's result to keep: offset rows skipped,
// then at most limit rows (0: no cap).
type sqlPage struct{ offset, limit int }

func (p sqlPage) keeps(index int) bool {
	return index >= p.offset && (p.limit == 0 || index < p.offset+p.limit)
}

// runSQL runs query and calls keep with each row of the page, as the driver
// scans it. It returns the result columns and the number of rows in the
// whole result.
func runSQL(ctx context.Context, db *sql.DB, query string, page sqlPage, keep func([]any)) ([]*sql.ColumnType, int, error) {
	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return nil, 0, queryError(err)
	}
	defer rows.Close()
	cols, err := rows.ColumnTypes()
	if err != nil {
		return nil, 0, err
	}
	total := 0
	for rows.Next() {
		if page.keeps(total) {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				return nil, 0, err
			}
			keep(vals)
		}
		total++
	}
	if err := rows.Err(); err != nil {
		return nil, 0, queryError(err)
	}
	return cols, total, nil
}

// queryError reports an error SQLite raised for the query as invalid_query;
// a busy database and other failures keep their own classification.
func queryError(err error) error {
	var se *sqlite.Error
	if store.IsBusy(err) || !errors.As(err, &se) {
		return err
	}
	return &cliError{err: err, code: contract.InvalidQuery, details: map[string]any{"sqlite_error": err.Error()},
		fix: "spindle schema", note: "check table and column names"}
}

// sqlColumns describes the result columns, duplicate names included.
func sqlColumns(cols []*sql.ColumnType) []contract.SQLColumn {
	out := make([]contract.SQLColumn, len(cols))
	for i, c := range cols {
		out[i] = contract.SQLColumn{Name: c.Name()}
		if t := c.DatabaseTypeName(); t != "" {
			out[i].DeclType = &t
		}
	}
	return out
}

// rawLine renders a row for --raw: tab-separated, NULL as empty, tabs and
// newlines inside values as spaces, no clipping.
func rawLine(vals []any) string {
	cells := make([]string, len(vals))
	for i, v := range vals {
		s := ""
		switch x := v.(type) {
		case nil:
		case []byte:
			s = string(x)
		default:
			s = fmt.Sprint(x)
		}
		cells[i] = strings.NewReplacer("\t", " ", "\n", " ").Replace(s)
	}
	return strings.Join(cells, "\t")
}

// cell renders a value for the table: NULL as NULL.
func cell(v any) string {
	switch x := v.(type) {
	case nil:
		return "NULL"
	case string:
		return x
	case []byte:
		return string(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case float64:
		return strconv.FormatFloat(x, 'g', -1, 64)
	default:
		return fmt.Sprint(x)
	}
}
