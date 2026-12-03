package cli

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/michaelyang12/spindle/internal/contract"
	"github.com/michaelyang12/spindle/schemas"
	"github.com/michaelyang12/spindle/schemas/schematest"
)

// docOK runs a command with --json, checks it exits 0 with nothing on
// stderr, validates stdout against the named output schema and decodes the
// document's data into v (when v is not nil).
func (e *cliEnv) docOK(schema string, v any, args ...string) {
	e.t.Helper()
	r := e.run(append(args, "--json")...)
	if r.code != 0 {
		e.t.Fatalf("spindle %s --json: exit %d\nstdout: %s\nstderr: %s", strings.Join(args, " "), r.code, r.stdout, r.stderr)
	}
	if r.stderr != "" {
		e.t.Errorf("spindle %s --json wrote to stderr: %s", strings.Join(args, " "), r.stderr)
	}
	if err := schematest.Validate(schema, []byte(r.stdout)); err != nil {
		e.t.Fatalf("spindle %s --json does not match %s: %v\n%s", strings.Join(args, " "), schema, err, r.stdout)
	}
	if v == nil {
		return
	}
	var doc struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal([]byte(r.stdout), &doc); err != nil {
		e.t.Fatal(err)
	}
	if err := json.Unmarshal(doc.Data, v); err != nil {
		e.t.Fatalf("decoding data of %s: %v", schema, err)
	}
}

func TestManifestCoversEveryCommand(t *testing.T) {
	e := newCLI(t)
	var out, errb bytes.Buffer
	root := e.app(&out, &errb).rootCmd()
	root.InitDefaultHelpCmd()
	root.InitDefaultCompletionCmd()
	var got []string
	for _, c := range runnable(root) {
		got = append(got, commandPath(c))
	}
	slices.Sort(got)
	var want []string
	for _, c := range contract.Commands {
		want = append(want, c.Path)
	}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("runnable commands and contract.Commands differ:\ncobra    %v\ncontract %v", got, want)
	}
}

func TestContractManifest(t *testing.T) {
	e := newCLI(t)
	var m contract.Manifest
	e.docOK("contract", &m, "contract")
	if m.Contract != contract.Version || len(m.Commands) != len(contract.Commands) {
		t.Errorf("manifest: contract %q, %d commands", m.Contract, len(m.Commands))
	}
	i := slices.IndexFunc(m.Commands, func(c contract.Command) bool { return strings.Join(c.Path, " ") == "plan apply" })
	if i < 0 {
		t.Fatal("plan apply missing")
	}
	apply := m.Commands[i]
	if !apply.Effects.RequiresConfirmation || apply.Effects.Lock == nil || *apply.Effects.Lock != "sync" {
		t.Errorf("plan apply effects: %+v", apply.Effects)
	}
	if !slices.ContainsFunc(apply.Flags, func(f contract.Flag) bool { return f.Name == "--json" }) {
		t.Errorf("plan apply flags lack --json: %+v", apply.Flags)
	}
	if !strings.Contains(e.ok("contract"), "plan apply") {
		t.Error("text manifest lacks plan apply")
	}
}

func TestContractSchema(t *testing.T) {
	e := newCLI(t)
	var s struct {
		Name   string         `json:"name"`
		URN    string         `json:"urn"`
		Schema map[string]any `json:"schema"`
	}
	e.docOK("contract.schema", &s, "contract", "schema", "plan.check")
	if s.URN != "urn:spindle:plan.check:2" || s.Schema["$id"] != s.URN {
		t.Errorf("contract schema plan.check: %s %v", s.URN, s.Schema["$id"])
	}
	raw, _, err := schemas.Read("urn:spindle:plan:1")
	if err != nil {
		t.Fatal(err)
	}
	if got := e.ok("contract", "schema", "urn:spindle:plan:1"); got != string(raw) {
		t.Error("text mode should print the schema file as is")
	}
	if r := e.fail("contract", "schema", "nope"); r.code != exitNotFound {
		t.Errorf("unknown schema: exit %d", r.code)
	}
}

func TestVersion(t *testing.T) {
	e := newCLI(t)
	var v versionInfo
	e.docOK("version", &v, "version")
	if v.Contract != contract.Version || v.Database.Status != "no_database" || v.Database.Exists {
		t.Errorf("version before sync: %+v", v)
	}
	e.docOK("version", nil, "--version")
	e.login()
	e.seedLibrary()
	e.ok("sync")
	e.docOK("version", &v, "version")
	if v.Database.Status != "current" || v.Database.SchemaVersion == nil {
		t.Errorf("version after sync: %+v", v.Database)
	}
}

func TestHelpDocuments(t *testing.T) {
	e := newCLI(t)
	e.docs = Docs{Agents: "# Using spindle\n", Skill: "---\nname: spindle\n"}
	var h helpDoc
	e.docOK("help", &h, "help", "agents")
	if h.MediaType != "text/markdown" || h.Topic == nil || *h.Topic != "agents" {
		t.Errorf("help agents: %+v", h)
	}
	e.docOK("help", &h, "plan", "apply", "--help")
	if h.MediaType != "text/plain" || h.Topic == nil || *h.Topic != "plan apply" || !strings.Contains(h.Text, "plan apply") {
		t.Errorf("plan apply --help: %+v", h)
	}
	e.docOK("help", &h, "help")
	if h.Topic != nil {
		t.Errorf("spindle help topic = %q, want null", *h.Topic)
	}
	if r := e.fail("help", "nope"); r.code != exitUsage {
		t.Errorf("unknown help topic: exit %d", r.code)
	}
}
