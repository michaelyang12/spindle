package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"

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

// checkErrorDoc holds every failing --json run to the error contract: one
// error document on stderr, valid against the error schema, whose exit code
// is the process's, and nothing on stdout.
func (e *cliEnv) checkErrorDoc(args []string, r result) {
	e.t.Helper()
	if r.stdout != "" {
		e.t.Errorf("spindle %s failed (exit %d) but wrote stdout:\n%s", strings.Join(args, " "), r.code, r.stdout)
	}
	if err := schematest.Validate("error", []byte(r.stderr)); err != nil {
		e.t.Fatalf("spindle %s: stderr is not a valid error document: %v\n%s", strings.Join(args, " "), err, r.stderr)
	}
	var doc contract.ErrorDocument
	if err := json.Unmarshal([]byte(r.stderr), &doc); err != nil {
		e.t.Fatal(err)
	}
	if doc.Error.ExitCode != r.code {
		e.t.Errorf("spindle %s: exit %d, error document says %d", strings.Join(args, " "), r.code, doc.Error.ExitCode)
	}
}

// failJSON runs a command with --json that must fail, and returns its
// error object.
func (e *cliEnv) failJSON(args ...string) (result, contract.Error) {
	e.t.Helper()
	r := e.fail(append(args, "--json")...)
	var doc contract.ErrorDocument
	if err := json.Unmarshal([]byte(r.stderr), &doc); err != nil {
		e.t.Fatalf("spindle %s: %v\n%s", strings.Join(args, " "), err, r.stderr)
	}
	return r, doc.Error
}

// fixArgv is the argv of the error's first non-retry action, as text.
func fixArgv(e contract.Error) string {
	for _, act := range e.Actions {
		if act.Kind != "retry" && act.Argv != nil {
			return actionText(act)
		}
	}
	return ""
}

// firstTag is the tag of a match result's first candidate, decoded from a
// test's error document.
func firstTag(m any) string {
	var r struct {
		Candidates struct {
			Items []struct {
				Entity struct{ Tag string }
			}
		}
	}
	data, _ := json.Marshal(m)
	if json.Unmarshal(data, &r) != nil || len(r.Candidates.Items) == 0 {
		return ""
	}
	return r.Candidates.Items[0].Entity.Tag
}

// unmigratedPartial are the commands whose partial results do not follow
// their contract-2 schema yet (migration-2.0.md step 8); partialOf does not
// validate them.
var unmigratedPartial = map[string]bool{"sync": true}

// partialOf decodes an error's partial result, checking its schema names
// the command's result schema and that its data is valid there.
func partialOf(e contract.Error, schema string, v any) bool {
	if e.Partial == nil || e.Partial.Schema != schemas.OutputURN(schema) {
		return false
	}
	data, _ := json.Marshal(e.Partial.Data)
	at := "2026-12-03T00:00:00.000Z"
	doc, _ := json.Marshal(contract.Document{Schema: e.Partial.Schema, Contract: contract.Version,
		Meta: contract.Meta{AsOf: at, GeneratedAt: at}, Data: json.RawMessage(data)})
	if err := schematest.Validate(schema, doc); err != nil && !unmigratedPartial[schema] {
		panic(fmt.Sprintf("partial %s data does not match its schema: %v\n%s", schema, err, data))
	}
	return json.Unmarshal(data, v) == nil
}

// TestBareGroupIsUsage: a command group run without a subcommand is a usage
// error naming its subcommands, for every group.
func TestBareGroupIsUsage(t *testing.T) {
	e := newCLI(t)
	var groups int
	var walk func(c *cobra.Command)
	walk = func(c *cobra.Command) {
		if c.Annotations["group"] == "true" {
			groups++
			path := strings.Fields(c.CommandPath())[1:]
			r, ej := e.failJSON(path...)
			subs, _ := ej.Details["subcommands"].([]any)
			if r.code != exitUsage || ej.Code != contract.Usage || len(subs) == 0 || fixArgv(ej) != c.CommandPath()+" --help" {
				t.Errorf("%s: exit %d %s", c.CommandPath(), r.code, r.stderr)
			}
		}
		for _, sub := range c.Commands() {
			walk(sub)
		}
	}
	walk(e.app(&bytes.Buffer{}, &bytes.Buffer{}).rootCmd())
	if groups < 5 {
		t.Fatalf("only %d groups found", groups)
	}
}

// matchDoc decodes a match result in tests.
type matchDoc struct {
	Status string `json:"status"`
	Query  struct {
		Raw             string                    `json:"raw"`
		Interpretations []contract.Interpretation `json:"interpretations"`
	} `json:"query"`
	Top *struct {
		MatchType string    `json:"match_type"`
		Source    string    `json:"source"`
		Entity    entityDoc `json:"entity"`
	} `json:"top"`
	Candidates struct {
		Items []struct {
			Rank      int       `json:"rank"`
			MatchType string    `json:"match_type"`
			Source    string    `json:"source"`
			Entity    entityDoc `json:"entity"`
		} `json:"items"`
		Total      int  `json:"total"`
		NextOffset *int `json:"next_offset"`
	} `json:"candidates"`
}

type entityDoc struct {
	Type, ID, URI, Name string
	Artists             []struct{ ID, Name string }
	Album               *struct{ ID, Name string }
}

// resolveDoc decodes urn:spindle:resolve:2 data in tests.
type resolveDoc struct {
	Outcome string `json:"outcome"`
	Counts  struct {
		Query     int `json:"query_count"`
		Unique    int `json:"unique_count"`
		Ambiguous int `json:"ambiguous_count"`
		None      int `json:"none_count"`
		Deferred  int `json:"deferred_count"`
	} `json:"counts"`
	Results []struct {
		Index          int     `json:"index"`
		Line           *int    `json:"line"`
		Why            *string `json:"why"`
		Status         string  `json:"status"`
		DeferredReason *string `json:"deferred_reason"`
		Retry          *struct {
			Source string `json:"source"`
		} `json:"retry"`
		Match matchDoc `json:"match"`
	} `json:"results"`
}
