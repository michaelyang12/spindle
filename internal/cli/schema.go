package cli

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/michaelyang12/spindle/internal/contract"
	"github.com/michaelyang12/spindle/internal/store"
)

func (a *app) schemaCmd() *cobra.Command {
	var showSQL bool
	cmd := &cobra.Command{
		Use:   "schema [table]",
		Short: "Describe the database tables and views (for writing spindle sql queries)",
		Long: `Describes every table and view with its columns, primary key and foreign
keys, and how track_affinity.score is computed. With a table or view name,
describes that one alone with its CREATE statement; --sql adds the CREATE
statements to the full listing.`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			db, err := a.openDB()
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			tables, err := store.Describe(ctx, db)
			if err != nil {
				return err
			}
			if len(args) == 1 {
				var match []contract.SchemaTable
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
				tables = withoutSQL(tables)
			}
			affinity, err := store.AffinityModel(ctx, db)
			if err != nil {
				return err
			}
			if a.jsonOut {
				version, err := store.UserVersion(ctx, db)
				if err != nil {
					return err
				}
				path, err := filepath.Abs(db.Path)
				if err != nil {
					return err
				}
				return a.writeDoc("schema", contract.SchemaResult{
					Database: contract.SchemaDatabase{Path: path, SchemaVersion: version},
					Tables:   contract.Complete(tables, contract.SchemaTablesOrder),
					Affinity: affinity,
				}, nil)
			}
			a.printSchema(tables, affinity)
			return nil
		},
	}
	cmd.Flags().BoolVar(&showSQL, "sql", false, "include each CREATE statement")
	return cmd
}

// withoutSQL is tables with their CREATE statements left out.
func withoutSQL(tables []contract.SchemaTable) []contract.SchemaTable {
	out := make([]contract.SchemaTable, len(tables))
	for i, t := range tables {
		t.SQL = nil
		out[i] = t
	}
	return out
}

// printSchema prints the tables for people, and the affinity formula.
func (a *app) printSchema(tables []contract.SchemaTable, affinity contract.AffinityModel) {
	for i, t := range tables {
		if i > 0 {
			fmt.Fprintln(a.stdout)
		}
		desc := ""
		if t.Description != nil {
			desc = *t.Description
		}
		fmt.Fprintf(a.stdout, "%s %s %s\n", a.color.heading(t.Name), a.color.dim("("+t.Kind+"):"), desc)
		key := map[string]bool{}
		for _, k := range t.PrimaryKey {
			key[k] = true
		}
		for _, c := range t.Columns {
			var attrs []string
			if key[c.Name] {
				attrs = append(attrs, "pk")
			}
			if c.NotNull && !key[c.Name] {
				attrs = append(attrs, "not null")
			}
			if c.References != nil {
				attrs = append(attrs, "-> "+c.References.Table+"."+c.References.Column)
			}
			line := "  " + a.color.bold(c.Name)
			if c.Type != nil {
				line += " " + a.color.yellow(*c.Type)
			}
			if len(attrs) > 0 {
				line += " " + a.color.dim("("+strings.Join(attrs, ", ")+")")
			}
			fmt.Fprintln(a.stdout, line)
		}
		if t.SQL != nil {
			fmt.Fprintf(a.stdout, "\n%s;\n", *t.SQL)
		}
	}
	fmt.Fprintln(a.stdout, "\n"+a.color.heading("Affinity:"))
	fmt.Fprintln(a.stdout, listItem(a.color, "- "+affinity.Formula+" Weights live in the affinity_weights view."))
	fmt.Fprintln(a.stdout, "\n"+a.color.dim("Timestamps are UTC RFC 3339 text. Query with: spindle sql \"SELECT ...\""))
}
