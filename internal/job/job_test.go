package job

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestParseReportsEveryProblem(t *testing.T) {
	_, err := Parse([]byte(`{"name": "Bad Name", "every": "5m", "limits": {"max_added": -1},
		"params": {"ok": "x", "bad-key": 1, "list": [1]},
		"steps": [
			{"op": "copy", "playlist": "a", "tracks": {"sql": "SELECT uri FROM t"}},
			{"op": "set", "playlist": "", "position": 0, "tracks": {"sql": "DELETE FROM t"}},
			{"op": "add", "playlist": "a", "tracks": {"sql": "SELECT uri FROM t WHERE x = :missing AND y = ':quoted' AND z = :ok AND j = :job"}}
		]}`))
	var inv *InvalidError
	if !errors.As(err, &inv) {
		t.Fatalf("err = %v", err)
	}
	var got []string
	for _, p := range inv.Problems {
		got = append(got, p.Where+": "+p.Message)
	}
	text := strings.Join(got, "\n")
	for _, want := range []string{
		`name: "Bad Name" is not a job name`,
		"every: every must be at least 15m",
		"limits: max_added must be 0 or more",
		`params: "bad-key" is not a parameter name`,
		"params: list must be a string, number or true/false",
		`step 1 (copy): unknown op "copy"`,
		"step 2 (set): playlist is required",
		"step 2 (set): only add takes position",
		"step 2 (set): tracks.sql: sql only runs SELECT",
		"step 3 (add): tracks.sql uses :missing, which params does not define",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in:\n%s", want, text)
		}
	}
	if strings.Contains(text, "quoted") || strings.Contains(text, ":ok") || strings.Contains(text, ":job") {
		t.Errorf("quoted text, defined params and :job are not problems:\n%s", text)
	}
}

func TestParseRefusesUnknownFieldsAndShowsTheFormat(t *testing.T) {
	_, err := Parse([]byte(`{"name": "x", "every": "1h", "steps": [], "when": "now"}`))
	if err == nil || !strings.Contains(err.Error(), `unknown field "when"`) || !strings.Contains(err.Error(), `"steps"`) {
		t.Fatalf("err = %v", err)
	}
	if _, err := Parse([]byte(`{"name": "x", "every": "sync", "steps": [{"op": "add", "playlist": "p", "tracks": {"sql": "SELECT 1 AS uri"}}]}`)); err != nil {
		t.Fatalf("valid job: %v", err)
	}
}

func TestQueryParams(t *testing.T) {
	got := QueryParams(`SELECT uri FROM t WHERE a = :one AND b = @two AND c = $three AND d = ':no' AND e = "x:no" AND f = :one AND g = [:no]`)
	if !slices.Equal(got, []string{"one", "two", "three"}) {
		t.Fatalf("params = %v", got)
	}
}

func TestDueAndNextRun(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	j := &Job{Every: "12h"}
	cases := []struct {
		last string
		due  bool
	}{
		{"", true},
		{"2026-12-10T00:00:00Z", true},
		{"2026-12-10T00:03:00Z", true}, // the hourly run started a little early
		{"2026-12-10T01:00:00Z", false},
	}
	for _, c := range cases {
		if got := j.Due(c.last, now); got != c.due {
			t.Errorf("Due(%q) = %v", c.last, got)
		}
	}
	if next := j.NextRun("2026-12-10T01:00:00Z"); !next.Equal(time.Date(2026, 12, 10, 13, 0, 0, 0, time.UTC)) {
		t.Errorf("NextRun = %v", next)
	}
	every := &Job{Every: EverySync}
	if !every.Due("2026-12-10T11:59:00Z", now) || !every.NextRun("2026-12-10T11:59:00Z").IsZero() {
		t.Error("an every-sync job is due at every run")
	}
}

func TestHashIgnoresFormattingAndLimitsDefault(t *testing.T) {
	a, err := Parse([]byte(`{"name":"x","every":"1h","steps":[{"op":"add","playlist":"p","tracks":{"sql":"SELECT 1 AS uri"}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	b, err := Parse([]byte("{\n  \"every\": \"1h\",\n  \"name\": \"x\",\n  \"steps\": [{\"tracks\": {\"sql\": \"SELECT 1 AS uri\"}, \"playlist\": \"p\", \"op\": \"add\"}]\n}"))
	if err != nil {
		t.Fatal(err)
	}
	if a.Hash() != b.Hash() {
		t.Error("hash depends on formatting")
	}
	if a.Limits.Added() != DefaultMaxAdded || a.Limits.Removed() != DefaultMaxRemoved {
		t.Errorf("default limits = %d, %d", a.Limits.Added(), a.Limits.Removed())
	}
}
