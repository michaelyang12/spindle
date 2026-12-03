package cli

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/michaelyang12/spindle/internal/contract"
)

// sqlDoc is the data of a spindle sql document, with each value kept as
// raw JSON so tests can check how it is written.
type sqlDoc struct {
	Columns []contract.SQLColumn             `json:"columns"`
	Rows    contract.List[[]json.RawMessage] `json:"rows"`
}

// sqlRows runs a query with --json, checks the document against the sql
// schema and returns its rows decoded.
func (e *cliEnv) sqlRows(query string, args ...string) [][]any {
	e.t.Helper()
	var doc struct {
		Rows contract.List[[]any] `json:"rows"`
	}
	e.docOK("sql", &doc, append([]string{"sql", query}, args...)...)
	return doc.Rows.Items
}

func TestSQLValues(t *testing.T) {
	e := syncedCLI(t)
	var doc sqlDoc
	e.docOK("sql", &doc, "sql", `SELECT name, name, 1.0 AS ratio, 0.5 AS half, 2.5e-7 AS tiny,
		9007199254740993 AS big, -9223372036854775808 AS least, 9007199254740991 AS safe,
		x'00ff' AS bytes, NULL AS none, 'text' AS s FROM tracks ORDER BY id LIMIT 1`)
	var names []string
	for _, c := range doc.Columns {
		names = append(names, c.Name)
	}
	if want := []string{"name", "name", "ratio", "half", "tiny", "big", "least", "safe", "bytes", "none", "s"}; !slices.Equal(names, want) {
		t.Fatalf("columns = %v, want %v", names, want)
	}
	if d := doc.Columns[0].DeclType; d == nil || *d != "TEXT" || doc.Columns[2].DeclType != nil {
		t.Errorf("decltypes = %+v", doc.Columns)
	}
	if len(doc.Rows.Items) != 1 {
		t.Fatalf("rows = %+v", doc.Rows)
	}
	got := make([]string, len(doc.Rows.Items[0]))
	for i, v := range doc.Rows.Items[0] {
		got[i] = string(v)
	}
	want := []string{"", "", "1.0", "0.5", "2.5e-7", `{"integer":"9007199254740993"}`, `{"integer":"-9223372036854775808"}`,
		"9007199254740991", `{"blob":"AP8="}`, "null", `"text"`}
	for i := 2; i < len(want); i++ {
		if got[i] != want[i] {
			t.Errorf("%s = %s, want %s", names[i], got[i], want[i])
		}
	}
	if got[0] != got[1] || !strings.HasPrefix(got[0], `"`) {
		t.Errorf("duplicate name columns = %s, %s", got[0], got[1])
	}
}

func TestSQLPaging(t *testing.T) {
	e := syncedCLI(t)
	const fifty = "WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 50) SELECT i FROM n"
	type want struct {
		items      int
		limit      *int
		offset     int
		nextOffset *int
	}
	n := func(i int) *int { return &i }
	for _, c := range []struct {
		args []string
		want want
	}{
		{[]string{fifty}, want{20, n(20), 0, n(20)}},
		{[]string{fifty + " LIMIT 30;"}, want{30, nil, 0, nil}},
		{[]string{fifty + " limit 30 offset 5"}, want{30, nil, 0, nil}},
		{[]string{fifty + " LIMIT 5, 30"}, want{30, nil, 0, nil}},
		{[]string{fifty + " -- LIMIT 5"}, want{20, n(20), 0, n(20)}},
		{[]string{fifty + " LIMIT 30 -- top"}, want{30, nil, 0, nil}},
		{[]string{fifty + " LIMIT 30", "--offset", "25"}, want{5, nil, 25, nil}},
		{[]string{fifty + " LIMIT 30", "--limit", "2"}, want{2, n(2), 0, n(2)}},
		{[]string{fifty, "--limit", "10", "--offset", "45"}, want{5, n(10), 45, nil}},
		{[]string{fifty, "--limit", "10", "--offset", "60"}, want{0, n(10), 60, nil}},
		{[]string{fifty, "--limit", "0"}, want{50, n(0), 0, nil}},
	} {
		var doc sqlDoc
		e.docOK("sql", &doc, append([]string{"sql"}, c.args...)...)
		r := doc.Rows
		total := 50
		if strings.Contains(c.args[0], "LIMIT 30") || strings.Contains(c.args[0], "limit 30") || strings.Contains(c.args[0], "LIMIT 5, 30") {
			total = 30
		}
		if len(r.Items) != c.want.items || r.Total != total || r.Offset != c.want.offset || len(r.Order) != 0 ||
			!equalPtr(r.Limit, c.want.limit) || !equalPtr(r.NextOffset, c.want.nextOffset) {
			t.Errorf("%v: items %d total %d limit %v offset %d next %v, want %+v", c.args, len(r.Items), r.Total,
				intOrNil(r.Limit), r.Offset, intOrNil(r.NextOffset), c.want)
		}
	}
	if rows := e.sqlRows(fifty, "--limit", "2", "--offset", "3"); len(rows) != 2 || rows[0][0] != 4.0 || rows[1][0] != 5.0 {
		t.Errorf("--offset rows = %v", rows)
	}
	for _, args := range [][]string{{"--limit", "-1"}, {"--offset", "-1"}} {
		if _, ej := e.failJSON(append([]string{"sql", "SELECT 1"}, args...)...); ej.Code != contract.Usage {
			t.Errorf("%v: code %s", args, ej.Code)
		}
	}
}

func equalPtr(a, b *int) bool { return (a == nil) == (b == nil) && (a == nil || *a == *b) }

func intOrNil(p *int) any {
	if p == nil {
		return nil
	}
	return *p
}

func TestSQLTextAndRaw(t *testing.T) {
	e := syncedCLI(t)
	out := e.ok("sql", "SELECT name FROM tracks ORDER BY name", "--limit", "2")
	if !strings.Contains(out, "Friday Morning") || strings.Contains(out, "Texas Sun") {
		t.Fatalf("sql:\n%s", out)
	}
	if !strings.Contains(out, "2 of 5 shown") || !strings.Contains(out, "Add WHERE or LIMIT") {
		t.Fatalf("sql footer missing:\n%s", out)
	}
	if out := e.ok("sql", "SELECT name FROM tracks ORDER BY name", "--limit", "2", "--offset", "2"); strings.Contains(out, "Friday Morning") || !strings.Contains(out, "2 of 5 shown") {
		t.Fatalf("--offset ignored:\n%s", out)
	}
	if out := e.ok("sql", "SELECT NULL AS a, 1.5 AS b, 'x' AS c"); !strings.Contains(out, "NULL") || !strings.Contains(out, "1.5") {
		t.Fatalf("cells:\n%s", out)
	}

	const fifty = "WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 50) SELECT i, NULL, 'a\tb' FROM n"
	raw := e.ok("sql", fifty, "--raw")
	lines := strings.Split(strings.TrimSuffix(raw, "\n"), "\n")
	if len(lines) != 50 || lines[0] != "1\t\ta b" {
		t.Fatalf("raw: %d lines, first %q", len(lines), lines[0])
	}
	if raw := e.ok("sql", fifty, "--raw", "--limit", "3", "--offset", "10"); raw != "11\t\ta b\n12\t\ta b\n13\t\ta b\n" {
		t.Fatalf("raw page = %q", raw)
	}
	if _, ej := e.failJSON("sql", "SELECT 1", "--raw"); ej.Code != contract.Usage {
		t.Fatalf("--raw --json: %+v", ej)
	}
}

func TestSQLRefusesWrites(t *testing.T) {
	e := syncedCLI(t)
	for _, q := range []string{
		"DELETE FROM saved_tracks",
		"VACUUM INTO '" + filepath.Join(t.TempDir(), "copy.db") + "'",
		"ATTACH '" + filepath.Join(t.TempDir(), "x.db") + "' AS x",
		"SELECT 1; DELETE FROM saved_tracks",
		"/* hi */ PRAGMA writable_schema = 1",
	} {
		r, ej := e.failJSON("sql", q)
		if r.code != exitUsage || ej.Code != contract.InvalidQuery || ej.Details["sqlite_error"] != nil || fixArgv(ej) != "spindle sql --help" {
			t.Errorf("%q not rejected up front: %d %+v", q, r.code, ej)
		}
	}
	e.ok("sql", "SELECT ';' AS semi; -- trailing comment")
	r, ej := e.failJSON("sql", "WITH x AS (SELECT 1) DELETE FROM saved_tracks")
	if msg, _ := ej.Details["sqlite_error"].(string); r.code != exitUsage || ej.Code != contract.InvalidQuery ||
		!strings.Contains(msg, "readonly") && !strings.Contains(msg, "read-only") {
		t.Fatalf("write not rejected: %s", r.stderr)
	}
	r, ej = e.failJSON("sql", "SELECT nope FROM nowhere")
	if msg, _ := ej.Details["sqlite_error"].(string); r.code != exitUsage || ej.Code != contract.InvalidQuery ||
		!strings.Contains(msg, "no such table") || fixArgv(ej) != "spindle schema" {
		t.Fatalf("unknown table: %s", r.stderr)
	}
	if rows := e.sqlRows("SELECT count(*) FROM saved_tracks"); rows[0][0] != 4.0 {
		t.Fatalf("rows deleted? %v", rows)
	}
}

func TestCheckReadOnlyQuery(t *testing.T) {
	ok := []string{"SELECT 1", " select 1 ;", "(SELECT 1)", "WITH a AS (SELECT 1) SELECT * FROM a", "VALUES (1)", "EXPLAIN SELECT 1", "SELECT 'a;b'", "SELECT 1 -- ; trailing"}
	for _, q := range ok {
		if err := checkReadOnlyQuery(q); err != nil {
			t.Errorf("%q rejected: %v", q, err)
		}
	}
	bad := []string{"", ";", "SELECT 1; SELECT 2", "PRAGMA foo", "ATTACH 'x' AS y", "VACUUM", "SELECT 'unterminated", "/* x", "INSERT INTO t VALUES (1)"}
	for _, q := range bad {
		if err := checkReadOnlyQuery(q); err == nil {
			t.Errorf("%q accepted", q)
		}
	}
}
