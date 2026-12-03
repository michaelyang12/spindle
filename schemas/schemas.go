// Package schemas embeds spindle's JSON Schemas (2020-12), the source of
// truth for its machine contract. See docs/contract/README.md.
//
// Files are named <name>.v<major>.json: common.v2.json holds shared
// definitions, out/ holds one schema per command output plus the error
// document, and in/ holds the input formats. Each file's $id is
// urn:spindle:<name>:<major>.
package schemas

import (
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"
)

//go:embed common.v2.json in/*.json out/*.json
var files embed.FS

// Kind says what a schema describes.
type Kind string

const (
	Common Kind = "common" // shared definitions
	Input  Kind = "input"  // a file or stream spindle reads
	Output Kind = "output" // a document spindle writes
)

// Info describes one embedded schema.
type Info struct {
	Name  string `json:"name"`
	URN   string `json:"urn"`
	Major int    `json:"major"`
	Kind  Kind   `json:"kind"`
	Path  string `json:"path"`
	Title string `json:"title"`
}

var index = mustIndex()

func mustIndex() []Info {
	var out []Info
	err := fs.WalkDir(files, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		info, err := describe(p)
		if err != nil {
			return err
		}
		out = append(out, info)
		return nil
	})
	if err != nil {
		panic(err)
	}
	slices.SortFunc(out, func(a, b Info) int { return strings.Compare(a.URN, b.URN) })
	return out
}

func describe(p string) (Info, error) {
	data, err := files.ReadFile(p)
	if err != nil {
		return Info{}, err
	}
	var head struct {
		ID    string `json:"$id"`
		Title string `json:"title"`
	}
	if err := json.Unmarshal(data, &head); err != nil {
		return Info{}, fmt.Errorf("%s: %w", p, err)
	}
	parts := strings.Split(head.ID, ":")
	if len(parts) != 4 || parts[0] != "urn" || parts[1] != "spindle" {
		return Info{}, fmt.Errorf("%s: $id %q is not urn:spindle:<name>:<major>", p, head.ID)
	}
	var major int
	if _, err := fmt.Sscanf(parts[3], "%d", &major); err != nil {
		return Info{}, fmt.Errorf("%s: $id %q: %w", p, head.ID, err)
	}
	if want := fmt.Sprintf("%s.v%d.json", parts[2], major); path.Base(p) != want {
		return Info{}, fmt.Errorf("%s: file name should be %s for $id %s", p, want, head.ID)
	}
	kind := Common
	switch path.Dir(p) {
	case "in":
		kind = Input
	case "out":
		kind = Output
	}
	return Info{Name: parts[2], URN: head.ID, Major: major, Kind: kind, Path: "schemas/" + p, Title: head.Title}, nil
}

// All lists every embedded schema, ordered by URN.
func All() []Info { return slices.Clone(index) }

// Lookup finds a schema by name ("plan.check") or URN
// ("urn:spindle:plan.check:2").
func Lookup(nameOrURN string) (Info, bool) {
	for _, s := range index {
		if s.URN == nameOrURN || s.Name == nameOrURN {
			return s, true
		}
	}
	return Info{}, false
}

// Read returns the bytes of the schema named by nameOrURN.
func Read(nameOrURN string) ([]byte, Info, error) {
	s, ok := Lookup(nameOrURN)
	if !ok {
		return nil, Info{}, fmt.Errorf("no schema named %q", nameOrURN)
	}
	data, err := files.ReadFile(strings.TrimPrefix(s.Path, "schemas/"))
	return data, s, err
}

// OutputURN returns the URN of the output schema with the given name, for
// the schema key of a result document. It panics on an unknown name, which
// is a programming error caught by the contract tests.
func OutputURN(name string) string {
	s, ok := Lookup(name)
	if !ok || s.Kind != Output {
		panic("schemas: no output schema " + name)
	}
	return s.URN
}
