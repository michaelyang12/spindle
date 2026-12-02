package cli

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/spf13/cobra"

	"github.com/michaelyang12/spindle/internal/store"
)

// ownLimit matches a query that ends in its own LIMIT clause.
var ownLimit = regexp.MustCompile(`(?is)\blimit\s+\d+(\s*(,|\s+offset\s+)\s*\d+)?\s*;?\s*$`)

func (a *app) sqlCmd() *cobra.Command {
	var limit int
	var raw bool
	cmd := &cobra.Command{
		Use:   `sql "<query>"`,
		Short: "Run one read-only SQL query against the database",
		Long: `Runs a single SELECT, WITH, VALUES or EXPLAIN statement on a read-only
connection. See the tables with: spindle schema

Tables and JSON show 20 rows unless --limit is given, or the query ends in
its own LIMIT, which is then the only cap.

--raw prints every row (no header, footer or row limit unless --limit is
given), columns separated by tabs, for piping into commands that read
stdin, such as spindle tag add - and spindle resolve -.`,
		Example: `  spindle sql "SELECT name FROM tracks ORDER BY fetched_at DESC LIMIT 5"
  spindle sql --raw "SELECT 'track:' || track_id FROM saved_tracks LIMIT 50" | spindle tag add - focus --reason "..."`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			query := args[0]
			if err := checkReadOnlyQuery(query); err != nil {
				return usageError(cmd, err)
			}
			if body, _, _ := splitStatement(query); !cmd.Flags().Changed("limit") && ownLimit.MatchString(body) {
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
			rows, err := db.QueryContext(cmd.Context(), query)
			if err != nil {
				return withFix(err, "spindle schema", "check table and column names")
			}
			defer rows.Close()
			cols, err := rows.Columns()
			if err != nil {
				return err
			}
			keys := uniqueNames(cols)
			var table [][]string
			items := []map[string]any{}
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
				if raw {
					if limit <= 0 || total <= limit {
						cells := make([]string, len(vals))
						for i, v := range vals {
							if b, ok := v.([]byte); ok {
								v = string(b)
							}
							cells[i] = strings.NewReplacer("\t", " ", "\n", " ").Replace(rawCell(v))
						}
						fmt.Fprintln(a.stdout, strings.Join(cells, "\t"))
					}
					continue
				}
				if limit > 0 && total > limit {
					continue
				}
				row := make([]string, len(cols))
				item := make(map[string]any, len(cols))
				for i, v := range vals {
					if b, ok := v.([]byte); ok {
						v = string(b)
					}
					item[keys[i]] = v
					row[i] = cell(v)
				}
				table = append(table, row)
				items = append(items, item)
			}
			if err := rows.Err(); err != nil {
				return err
			}
			if raw {
				return nil
			}
			const hint = "Add WHERE or LIMIT to the query, or pass --limit N (0 for all)."
			if a.jsonOut {
				return a.writeJSON(struct {
					Columns []string `json:"columns"`
					store.List[map[string]any]
				}{keys, store.NewList(items, total, hint)})
			}
			a.printRows(cols, table, total, hint)
			return nil
		},
	}
	addLimitFlag(cmd, &limit)
	cmd.Flags().BoolVar(&raw, "raw", false, "print rows as tab-separated lines with no header, footer or default limit")
	cmd.PreRunE = func(cmd *cobra.Command, _ []string) error {
		if raw && a.jsonOut {
			return usageError(cmd, errors.New("--raw and --json are separate formats; pick one"))
		}
		if raw && !cmd.Flags().Changed("limit") {
			limit = 0
		}
		return nil
	}
	return cmd
}

// rawCell renders a value for --raw: NULL as empty, no clipping.
func rawCell(v any) string {
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}

// checkReadOnlyQuery allows exactly one statement that starts with SELECT,
// WITH, VALUES or EXPLAIN. The connection is read-only, but VACUUM INTO and
// ATTACH can still create files, and spindle may run without prompts.
func checkReadOnlyQuery(q string) error {
	body, rest, err := splitStatement(q)
	if err != nil {
		return err
	}
	if strings.TrimSpace(rest) != "" {
		return errors.New("sql runs one statement; remove everything after the first ';'")
	}
	word := strings.ToUpper(firstWord(body))
	switch word {
	case "SELECT", "WITH", "VALUES", "EXPLAIN":
		return nil
	case "":
		return errors.New("empty query")
	}
	return fmt.Errorf("sql only runs SELECT, WITH, VALUES or EXPLAIN queries, not %s", word)
}

// splitStatement returns the first statement with comments blanked out, and
// whatever follows its terminating semicolon (comments and whitespace only
// are allowed there).
func splitStatement(q string) (string, string, error) {
	var b strings.Builder
	for i := 0; i < len(q); i++ {
		c := q[i]
		switch {
		case c == '\'' || c == '"' || c == '`' || c == '[':
			end := c
			if c == '[' {
				end = ']'
			}
			j := i + 1
			for j < len(q) && q[j] != end {
				j++
			}
			if j >= len(q) {
				return "", "", errors.New("unterminated quote in query")
			}
			b.WriteString(q[i : j+1])
			i = j
		case c == '-' && i+1 < len(q) && q[i+1] == '-':
			for i < len(q) && q[i] != '\n' {
				i++
			}
			b.WriteByte(' ')
		case c == '/' && i+1 < len(q) && q[i+1] == '*':
			end := strings.Index(q[i+2:], "*/")
			if end < 0 {
				return "", "", errors.New("unterminated comment in query")
			}
			i += end + 3
			b.WriteByte(' ')
		case c == ';':
			rest, _, err := splitStatement(q[i+1:])
			return b.String(), rest, err
		default:
			b.WriteByte(c)
		}
	}
	return b.String(), "", nil
}

func firstWord(s string) string {
	s = strings.TrimLeftFunc(s, func(r rune) bool { return unicode.IsSpace(r) || r == '(' })
	end := strings.IndexFunc(s, func(r rune) bool { return !unicode.IsLetter(r) })
	if end < 0 {
		return s
	}
	return s[:end]
}

// uniqueNames suffixes repeated column names (name, name_2) so JSON objects
// keep every column.
func uniqueNames(cols []string) []string {
	taken := map[string]bool{}
	for _, c := range cols {
		taken[c] = true
	}
	used := map[string]bool{}
	out := make([]string, len(cols))
	for i, c := range cols {
		name := c
		for n := 2; used[name]; n++ {
			if cand := fmt.Sprintf("%s_%d", c, n); !taken[cand] && !used[cand] {
				name = cand
			}
		}
		used[name] = true
		out[i] = name
	}
	return out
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
