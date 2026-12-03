package cli

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/michaelyang12/spindle/internal/store"
)

func (a *app) schemaCmd() *cobra.Command {
	var showSQL bool
	cmd := &cobra.Command{
		Use:   "schema [table]",
		Short: "Describe the database tables and views (for writing spindle sql queries)",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			db, err := a.openDB()
			if err != nil {
				return err
			}
			tables, err := store.Describe(cmd.Context(), db)
			if err != nil {
				return err
			}
			if len(args) == 1 {
				var match []store.TableInfo
				for _, t := range tables {
					if t.Name == args[0] {
						match = append(match, t)
					}
				}
				if len(match) == 0 {
					return &cliError{err: relabel(fmt.Sprintf("no table or view named %q", args[0]), &store.NotFoundError{Kind: "table", Query: args[0], ByID: true}), fix: "spindle schema"}
				}
				tables, showSQL = match, true
			}
			if !showSQL {
				for i := range tables {
					tables[i].SQL = ""
				}
			}
			formula, err := store.AffinityFormula(cmd.Context(), db)
			if err != nil {
				return err
			}
			schemaNotes := []string{formula}
			if a.jsonOut {
				return a.writeJSON(map[string]any{"tables": tables, "notes": schemaNotes, "db": db.Path})
			}
			for i, t := range tables {
				if i > 0 {
					fmt.Fprintln(a.stdout)
				}
				fmt.Fprintf(a.stdout, "%s %s %s\n", a.color.heading(t.Name), a.color.dim("("+t.Kind+"):"), t.Description)
				for _, c := range t.Columns {
					var attrs []string
					if c.PK {
						attrs = append(attrs, "pk")
					}
					if c.NotNull && !c.PK {
						attrs = append(attrs, "not null")
					}
					if c.Ref != "" {
						attrs = append(attrs, "-> "+c.Ref)
					}
					line := "  " + a.color.bold(c.Name)
					if c.Type != "" {
						line += " " + a.color.yellow(c.Type)
					}
					if len(attrs) > 0 {
						line += " " + a.color.dim("("+strings.Join(attrs, ", ")+")")
					}
					fmt.Fprintln(a.stdout, line)
				}
				if showSQL && t.SQL != "" {
					fmt.Fprintf(a.stdout, "\n%s;\n", t.SQL)
				}
			}
			if len(schemaNotes) > 0 {
				fmt.Fprintln(a.stdout, "\n"+a.color.heading("Notes:"))
				for _, n := range schemaNotes {
					fmt.Fprintln(a.stdout, listItem(a.color, "- "+n))
				}
			}
			fmt.Fprintln(a.stdout, "\n"+a.color.dim("Timestamps are UTC RFC 3339 text. Query with: spindle sql \"SELECT ...\""))
			return nil
		},
	}
	cmd.Flags().BoolVar(&showSQL, "sql", false, "include each CREATE statement")
	return cmd
}
