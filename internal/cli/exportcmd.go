package cli

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"
	"go.yaml.in/yaml/v3"

	"github.com/michaelyang12/spindle/internal/store"
)

func (a *app) exportCmd() *cobra.Command {
	var output string
	cmd := &cobra.Command{
		Use:   "export",
		Short: "Write the tag vocabulary and the full judgment history as YAML (JSON with --json)",
		Long: `Exports every vocabulary tag (retired ones included) with its aliases and
every judgment (tag adds, removes and notes, oldest first) with its
subject's name, for review or backup. Writes YAML to stdout (JSON with
--json), or to --output, whose extension picks the format (.json for JSON,
otherwise YAML); --json then prints a JSON summary.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			db, err := a.existingDB()
			if err != nil {
				return err
			}
			exp, err := store.BuildExport(cmd.Context(), db)
			if err != nil {
				return err
			}
			if output == "" {
				if a.jsonOut {
					return a.writeJSON(exp)
				}
				return writeYAML(a.stdout, exp)
			}
			var buf bytes.Buffer
			if strings.EqualFold(filepath.Ext(output), ".json") {
				err = writeJSONTo(&buf, exp)
			} else {
				err = writeYAML(&buf, exp)
			}
			if err != nil {
				return err
			}
			if err := os.WriteFile(output, buf.Bytes(), 0o644); err != nil {
				return withFix(err, "spindle export --output <path in a writable directory>", "")
			}
			if a.jsonOut {
				return a.writeJSON(map[string]any{"path": output, "vocab": len(exp.Vocab), "judgments": len(exp.Judgments)})
			}
			fmt.Fprintf(a.stdout, "Wrote %d tags and %d judgments to %s.\n", len(exp.Vocab), len(exp.Judgments), output)
			return nil
		},
	}
	cmd.Flags().StringVarP(&output, "output", "o", "", "write to this file (.json for JSON, otherwise YAML)")
	return cmd
}

func writeYAML(w io.Writer, v any) error {
	enc := yaml.NewEncoder(w)
	enc.SetIndent(2)
	if err := enc.Encode(v); err != nil {
		return err
	}
	return enc.Close()
}
