package schemas_test

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/michaelyang12/spindle/schemas"
	"github.com/michaelyang12/spindle/schemas/schematest"
)

func TestSchemasCompile(t *testing.T) {
	if err := schematest.Compile(); err != nil {
		t.Fatal(err)
	}
	if len(schemas.All()) < 40 {
		t.Fatalf("only %d schemas embedded", len(schemas.All()))
	}
}

func TestOutputSchemasShareTheDocumentShape(t *testing.T) {
	for _, s := range schemas.All() {
		if s.Kind != schemas.Output {
			continue
		}
		data, _, err := schemas.Read(s.URN)
		if err != nil {
			t.Fatal(err)
		}
		var doc struct {
			Required   []string `json:"required"`
			Properties map[string]struct {
				Const string `json:"const"`
			} `json:"properties"`
		}
		if err := json.Unmarshal(data, &doc); err != nil {
			t.Fatal(err)
		}
		want := "schema contract meta data"
		if s.Name == "error" {
			want = "schema contract error"
		}
		if got := strings.Join(doc.Required, " "); got != want {
			t.Errorf("%s: top-level required %q, want %q", s.Name, got, want)
		}
		if doc.Properties["schema"].Const != s.URN {
			t.Errorf("%s: schema const %q, want %q", s.Name, doc.Properties["schema"].Const, s.URN)
		}
	}
}

// TestExamples validates schemas/examples/{valid,invalid}/{in,out}/<name>/:
// every valid example must pass and every invalid one must fail. A .jsonl
// file holds one document per non-blank line, each judged on its own.
func TestExamples(t *testing.T) {
	seen := map[string]bool{}
	for _, verdict := range []string{"valid", "invalid"} {
		root := filepath.Join("examples", verdict)
		err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			name := filepath.Base(filepath.Dir(p))
			if verdict == "valid" {
				seen[name] = true
			}
			for i, doc := range documents(t, p) {
				err := schematest.Validate(name, doc)
				switch {
				case verdict == "valid" && err != nil:
					t.Errorf("%s #%d: %v", p, i, err)
				case verdict == "invalid" && err == nil:
					t.Errorf("%s #%d: valid, want invalid", p, i)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, s := range schemas.All() {
		if s.Kind != schemas.Common && !seen[s.Name] {
			t.Errorf("%s has no valid example under schemas/examples/valid", s.Name)
		}
	}
}

func documents(t *testing.T, p string) [][]byte {
	t.Helper()
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Ext(p) != ".jsonl" {
		return [][]byte{data}
	}
	var out [][]byte
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		if line := bytes.TrimSpace(sc.Bytes()); len(line) > 0 {
			out = append(out, bytes.Clone(line))
		}
	}
	return out
}

func TestLookup(t *testing.T) {
	for _, q := range []string{"plan.check", "urn:spindle:plan.check:2"} {
		if s, ok := schemas.Lookup(q); !ok || s.Kind != schemas.Output || s.Path != "schemas/out/plan.check.v2.json" {
			t.Errorf("Lookup(%q) = %+v, %v", q, s, ok)
		}
	}
	if s, ok := schemas.Lookup("plan"); !ok || s.URN != "urn:spindle:plan:1" || s.Kind != schemas.Input {
		t.Errorf("Lookup(plan) = %+v, %v", s, ok)
	}
}
