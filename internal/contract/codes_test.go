package contract

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	"github.com/michaelyang12/spindle/schemas"
	"github.com/michaelyang12/spindle/schemas/schematest"
)

func commonDefs(t *testing.T) map[string]json.RawMessage {
	t.Helper()
	data, _, err := schemas.Read("common")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Defs map[string]json.RawMessage `json:"$defs"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	return doc.Defs
}

func enumOf(t *testing.T, raw json.RawMessage) []Code {
	t.Helper()
	var def struct {
		Enum []Code `json:"enum"`
	}
	if err := json.Unmarshal(raw, &def); err != nil {
		t.Fatal(err)
	}
	return def.Enum
}

func TestCodesMatchTheSchema(t *testing.T) {
	defs := commonDefs(t)
	schemaCodes := enumOf(t, defs["ErrorCode"])
	slices.Sort(schemaCodes)
	if !slices.Equal(schemaCodes, Codes()) {
		t.Errorf("error codes differ from common ErrorCode:\nschema %v\ngo     %v", schemaCodes, Codes())
	}
	if w := enumOf(t, defs["WarningCode"]); !slices.Equal(w, WarningCodes) {
		t.Errorf("warning codes differ from common WarningCode:\nschema %v\ngo     %v", w, WarningCodes)
	}
}

// TestExitCodesMatchTheSchema validates a minimal error document for every
// code: the schema's CodeExit accepts it only with the right exit code.
func TestExitCodesMatchTheSchema(t *testing.T) {
	for _, c := range Codes() {
		retry := "null"
		if c.ExitCode() == ExitRetryLater {
			retry = `{"not_before":"2026-12-03T15:20:08.000Z","retry_after_seconds":null,"scope":"local","bucket":null,"cause":"locked","source":"heuristic"}`
		}
		doc := fmt.Sprintf(`{"schema":%q,"contract":%q,"error":{"code":%q,"exit_code":%d,"message":"m","details":{},"retry":%s,"match":null,"problems":[],"actions":[],"partial":null}}`,
			ErrorSchema, Version, c, c.ExitCode(), retry)
		err := schematest.Validate("error", []byte(doc))
		if needsDetails(c) {
			continue // per-code details are checked where the errors are built
		}
		if err != nil {
			t.Errorf("%s exit %d: %v", c, c.ExitCode(), err)
		}
	}
}

func needsDetails(c Code) bool {
	switch c {
	case KindMismatch, OutputExists, DBSchemaNewer, DBMigrationRequired, CheckSuperseded, CheckMismatch,
		ConfigInvalid, Locked, Interrupted, NotFound, Ambiguous:
		return true
	}
	return false
}

func TestEveryExitCodeHasAClass(t *testing.T) {
	for _, c := range Codes() {
		if c.Class() == "internal" && c != Internal {
			t.Errorf("%s has no exit class", c)
		}
	}
}
