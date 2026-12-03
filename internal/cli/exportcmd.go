package cli

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
	"go.yaml.in/yaml/v3"

	"github.com/michaelyang12/spindle/internal/contract"
	"github.com/michaelyang12/spindle/internal/jsontree"
	"github.com/michaelyang12/spindle/internal/store"
)

func (a *app) exportCmd() *cobra.Command {
	var output string
	var overwrite bool
	cmd := &cobra.Command{
		Use:   "export",
		Short: "Write the tag vocabulary and the full judgment history (urn:spindle:export:2)",
		Long: `Exports every vocabulary tag (retired ones included) with its aliases and
every judgment (tag adds, removes and notes, oldest first) with its
subject, cause and reason, for review or backup. With --json, stdout is the
urn:spindle:export:2 document; without, its YAML rendering (the same keys
and nulls). --output writes the document to a file instead, JSON when the
path ends in .json and YAML otherwise, atomically; an existing file is
refused (output_exists) unless --overwrite. stdout then reports what was
written (urn:spindle:export.write:2 with --json).`,
		Example: `  spindle export --json > judgments.json
  spindle export -o ~/spindle-judgments.yaml --overwrite`,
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
			now := a.clock()
			var buf bytes.Buffer
			if err := writeJSONTo(&buf, contract.NewDocument("export", exp, a.evalTime(), now, nil)); err != nil {
				return err
			}
			doc := buf.Bytes()
			if output == "" {
				if a.jsonOut {
					_, err := a.stdout.Write(doc)
					return err
				}
				out, err := jsonToYAML(doc)
				if err != nil {
					return err
				}
				_, err = a.stdout.Write(out)
				return err
			}
			path, err := filepath.Abs(output)
			if err != nil {
				return err
			}
			format, body := "yaml", []byte(nil)
			if strings.EqualFold(filepath.Ext(path), ".json") {
				format, body = "json", doc
			} else if body, err = jsonToYAML(doc); err != nil {
				return err
			}
			if err := writeOutputFile(path, body, overwrite, "spindle export -o "+store.ShellQuote(output)+" --overwrite"); err != nil {
				return err
			}
			sum := sha256.Sum256(body)
			w := exportWrite{Path: path, Format: format, Bytes: len(body), SHA256: hex.EncodeToString(sum[:]),
				VocabTagCount: exp.Vocab.Total, JudgmentCount: exp.Judgments.Total}
			if a.jsonOut {
				return a.writeDoc("export.write", w, nil)
			}
			fmt.Fprintf(a.stdout, "Wrote %s and %s to %s.\n", plural(w.VocabTagCount, "tag", "tags"), plural(w.JudgmentCount, "judgment", "judgments"), path)
			return nil
		},
	}
	cmd.Flags().StringVarP(&output, "output", "o", "", "write to this file (.json for JSON, otherwise YAML)")
	cmd.Flags().BoolVar(&overwrite, "overwrite", false, "replace --output if it exists")
	return cmd
}

// exportWrite is the data of urn:spindle:export.write:2.
type exportWrite struct {
	Path          string `json:"path"`
	Format        string `json:"format"`
	Bytes         int    `json:"bytes"`
	SHA256        string `json:"sha256"`
	VocabTagCount int    `json:"vocab_tag_count"`
	JudgmentCount int    `json:"judgment_count"`
}

// jsonToYAML renders a JSON document as YAML with the same keys, in the same
// order, and the same nulls.
func jsonToYAML(doc []byte) ([]byte, error) {
	root, err := jsontree.Parse(doc)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(yamlNode(root)); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func yamlNode(n *jsontree.Node) *yaml.Node {
	switch n.Kind {
	case jsontree.Object:
		out := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		for _, m := range n.Members {
			out.Content = append(out.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: m.Key}, yamlNode(m.Val))
		}
		return out
	case jsontree.Array:
		out := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
		for _, it := range n.Items {
			out.Content = append(out.Content, yamlNode(it))
		}
		return out
	case jsontree.String:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: n.Str}
	case jsontree.Number:
		tag := "!!float"
		if _, ok := n.Integer(); ok {
			tag = "!!int"
		}
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: tag, Value: n.Num.String()}
	case jsontree.Boolean:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: strconv.FormatBool(n.Bool)}
	}
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!null", Value: "null"}
}
