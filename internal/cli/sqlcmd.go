package cli

import (
	"fmt"
	"strconv"

	"github.com/spf13/cobra"

	"github.com/michaelyang12/spindle/internal/store"
)

func (a *app) sqlCmd() *cobra.Command {
	var limit int
	cmd := &cobra.Command{
		Use:   `sql "<query>"`,
		Short: "Run a read-only SQL query against the database",
		Long: `Runs one query on a read-only connection; writes are rejected by SQLite.
See the tables with: spindle schema`,
		Example: `  spindle sql "SELECT name FROM tracks ORDER BY fetched_at DESC LIMIT 5"`,
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if _, err := a.existingDB(); err != nil {
				return err
			}
			a.close()
			db, err := store.OpenReadOnly(a.paths.DBFile())
			if err != nil {
				return err
			}
			defer db.Close()
			rows, err := db.QueryContext(cmd.Context(), args[0])
			if err != nil {
				return withFix(err, "spindle schema   (to check table and column names)")
			}
			defer rows.Close()
			cols, err := rows.Columns()
			if err != nil {
				return err
			}
			var table [][]string
			var items []map[string]any
			total := 0
			for rows.Next() {
				vals := make([]any, len(cols))
				ptrs := make([]any, len(cols))
				for i := range vals {
					ptrs[i] = &vals[i]
				}
				if err := rows.Scan(ptrs...); err != nil {
					return err
				}
				total++
				if limit > 0 && total > limit {
					continue
				}
				row := make([]string, len(cols))
				item := make(map[string]any, len(cols))
				for i, v := range vals {
					if b, ok := v.([]byte); ok {
						v = string(b)
					}
					item[cols[i]] = v
					row[i] = cell(v)
				}
				table = append(table, row)
				items = append(items, item)
			}
			if err := rows.Err(); err != nil {
				return err
			}
			if items == nil {
				items = []map[string]any{}
			}
			const hint = "Add WHERE or LIMIT to the query, or pass --limit N (0 for all)."
			if a.jsonOut {
				out := struct {
					Columns []string `json:"columns"`
					listJSON
				}{cols, listJSON{Items: items, Total: total, Shown: len(items)}}
				if total > len(items) {
					out.Hint = hint
				}
				return a.writeJSON(out)
			}
			return a.printList(cols, table, items, total, hint)
		},
	}
	addLimitFlag(cmd, &limit)
	return cmd
}

func cell(v any) string {
	switch x := v.(type) {
	case nil:
		return "NULL"
	case string:
		return x
	case int64:
		return strconv.FormatInt(x, 10)
	case float64:
		return strconv.FormatFloat(x, 'g', -1, 64)
	default:
		return fmt.Sprint(x)
	}
}
