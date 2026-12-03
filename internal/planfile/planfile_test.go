package planfile_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/michaelyang12/spindle/internal/planfile"
	"github.com/michaelyang12/spindle/schemas/schematest"
)

func TestHashVectors(t *testing.T) {
	data, err := os.ReadFile("../../schemas/plan-hash.vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Vectors []struct {
			Name      string          `json:"name"`
			Plan      json.RawMessage `json:"plan"`
			Canonical string          `json:"canonical"`
			Hash      string          `json:"plan_hash"`
		} `json:"vectors"`
	}
	if err := json.Unmarshal(data, &file); err != nil {
		t.Fatal(err)
	}
	for _, v := range file.Vectors {
		p, err := planfile.Parse(v.Plan)
		if err != nil {
			t.Errorf("%s: %v", v.Name, err)
			continue
		}
		if got := planfile.Canonical(p.Normalized()); got != v.Canonical {
			t.Errorf("%s: canonical\n%s\nwant\n%s", v.Name, got, v.Canonical)
		}
		if got := p.Hash(); got != v.Hash {
			t.Errorf("%s: hash %s, want %s", v.Name, got, v.Hash)
		}
		if planfile.HashJSON(v.Plan) != v.Hash {
			t.Errorf("%s: HashJSON differs", v.Name)
		}
	}
}

// The parser accepts exactly what the plan:1 schema accepts.
func TestParseAgreesWithSchema(t *testing.T) {
	for _, valid := range []bool{true, false} {
		dir := "../../schemas/examples/invalid/in/plan"
		if valid {
			dir = "../../schemas/examples/valid/in/plan"
		}
		files, err := filepath.Glob(filepath.Join(dir, "*.json"))
		if err != nil || len(files) == 0 {
			t.Fatalf("no examples in %s: %v", dir, err)
		}
		for _, f := range files {
			data, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			schemaOK := schematest.Validate("urn:spindle:plan:1", data) == nil
			_, perr := planfile.Parse(data)
			if schemaOK != valid || (perr == nil) != valid {
				t.Errorf("%s: schema valid %v, parse error %v; want valid %v", f, schemaOK, perr, valid)
			}
		}
	}
}

type want struct {
	code, pointer string
	line          int
}

func problems(t *testing.T, doc string) []want {
	t.Helper()
	_, err := planfile.Parse([]byte(doc))
	ie, ok := err.(*planfile.InvalidError)
	if !ok {
		t.Fatalf("Parse(%s) = %v, want an InvalidError", doc, err)
	}
	var out []want
	for _, p := range ie.Problems {
		ptr := "<nil>"
		if p.Pointer != nil {
			ptr = *p.Pointer
		}
		out = append(out, want{p.Code, ptr, p.Line})
		if p.Severity != "error" || p.Details == nil {
			t.Errorf("problem %+v", p)
		}
	}
	return out
}

func TestEveryProblemLocated(t *testing.T) {
	doc := `{
  "version": 1,
  "extra": true,
  "ops": [
    {"op": "add", "playlist": "Mix", "tracks": ["spotify:track:2V5VQIpKLaIAuuKfWcl9Sq", "nope", {"uri": 5}], "why2": "x"},
    {"op": "create", "name": "  ", "public": "yes"},
    {"op": "shuffle"},
    {"op": "delete", "playlists": ["a", "b", "a"]},
    {"op": "rename", "playlist": "Mix"},
    {"op": "add", "playlist": "Mix", "tracks": [], "position": -1}
  ]
}`
	got := problems(t, doc)
	exp := []want{
		{"unknown_field", "/extra", 3},
		{"invalid_uri", "/ops/0/tracks/1", 5},
		{"invalid_type", "/ops/0/tracks/2/uri", 5},
		{"unknown_field", "/ops/0/why2", 5},
		{"invalid_value", "/ops/1/name", 6},
		{"invalid_type", "/ops/1/public", 6},
		{"invalid_value", "/ops/2/op", 7},
		{"duplicate_playlist", "/ops/3/playlists/2", 8},
		{"rename_without_change", "/ops/4", 9},
		{"invalid_value", "/ops/5/position", 10},
		{"invalid_value", "/ops/5/tracks", 10},
	}
	if !slices.Equal(got, exp) {
		t.Fatalf("problems:\n%v\nwant\n%v", got, exp)
	}
}

func TestSyntaxAndVersion(t *testing.T) {
	for doc, w := range map[string]want{
		"{\n  \"ops\": [\n    {\"op\": \"set\",}\n  ]\n}": {"json_syntax", "<nil>", 3},
		"\xef\xbb\xbf{}":                                               {"json_syntax", "<nil>", 1},
		`{"ops": [{"op": "set", "op": "add"}]}`:                        {"json_syntax", "<nil>", 1},
		`{"version": 2, "ops": [{"op": "delete", "playlist": "x"}]}`:   {"version_unsupported", "/version", 1},
		`{"version": "1", "ops": [{"op": "delete", "playlist": "x"}]}`: {"invalid_type", "/version", 1},
		`{"ops": [{"op": "delete", "playlist": "x"}]} {}`:              {"json_syntax", "<nil>", 1},
		`[]`: {"invalid_type", "", 1},
	} {
		got := problems(t, doc)
		if len(got) != 1 || got[0] != w {
			t.Errorf("%q: %v, want %v", doc, got, w)
		}
	}
	p, err := planfile.Parse([]byte(`{"ops": [{"op": "delete", "playlist": "x"}]}`))
	if err != nil || !p.VersionMissing || len(p.Warnings) != 1 || p.Warnings[0].Code != "plan_version_missing" || p.Warnings[0].Severity != "warning" {
		t.Fatalf("missing version: %+v %v", p, err)
	}
}

func TestParseReadsEveryKey(t *testing.T) {
	doc := `{"version": 1, "description": "d", "undoes": {"apply_id": 4, "playlists": ["spotify:playlist:37i9dQZF1DXcBWIGoYBM5M"], "later_applies": [6]},
	"ops": [
	  {"op": "add", "playlist": "Mix", "why": "op why", "position": 0, "allow_duplicates": true,
	   "tracks": ["https://open.spotify.com/intl-de/track/2V5VQIpKLaIAuuKfWcl9Sq?si=x", {"uri": "spotify:episode:6Ga9n1uOhK1T1F1oTeNFMw", "why": "w"}]},
	  {"op": "restore", "playlists": ["a", "b"], "public": true},
	  {"op": "rename", "playlist": "Mix", "description": ""}
	]}`
	p, err := planfile.Parse([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	add := p.Ops[0]
	if *p.Description != "d" || p.Undoes.ApplyID != 4 || p.Undoes.Playlists[0] != "37i9dQZF1DXcBWIGoYBM5M" || p.Undoes.LaterApplies[0] != 6 ||
		*add.Why != "op why" || *add.Position != 0 || !add.AllowDuplicates ||
		!slices.Equal(add.Tracks, []string{"spotify:track:2V5VQIpKLaIAuuKfWcl9Sq", "spotify:episode:6Ga9n1uOhK1T1F1oTeNFMw"}) ||
		add.TrackWhy[0] != nil || *add.TrackWhy[1] != "w" {
		t.Fatalf("add = %+v", add)
	}
	if r := p.Ops[1]; !slices.Equal(r.Refs(), []string{"a", "b"}) || !*r.Public || r.RefPointer(1, 1) != "/ops/1/playlists/1" {
		t.Fatalf("restore = %+v", r)
	}
	if r := p.Ops[2]; r.Description == nil || *r.Description != "" || r.RefPointer(2, 0) != "/ops/2/playlist" {
		t.Fatalf("rename = %+v", r)
	}
	if line, col := p.Locate("/ops/0/tracks/1/why"); line != 4 || col < 50 {
		t.Fatalf("locate = %d:%d", line, col)
	}
	if line, _ := p.Locate("/ops/2/name"); line != 6 {
		t.Fatalf("locate missing key = %d (want its op's line)", line)
	}
	if !strings.Contains(planfile.Canonical(p.Normalized()), `"description":""`) {
		t.Fatal("a rename's empty description is an effect")
	}
}

func TestMarshalRoundTrips(t *testing.T) {
	doc := `{"description": "d", "ops": [
	  {"op": "create", "name": "N", "why": "w", "tracks": ["spotify:track:2V5VQIpKLaIAuuKfWcl9Sq", {"uri": "spotify:track:6Ga9n1uOhK1T1F1oTeNFMw", "why": "x"}]},
	  {"op": "set", "playlist": "N", "tracks": []},
	  {"op": "delete", "playlists": ["a"]}]}`
	p, err := planfile.Parse([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	q, err := planfile.Parse(data)
	if err != nil || q.Hash() != p.Hash() || *q.Ops[0].Why != "w" || *q.Ops[0].TrackWhy[1] != "x" || q.Ops[1].Tracks == nil || q.VersionMissing {
		t.Fatalf("round trip %s: %+v %v", data, q, err)
	}
	if schematest.Validate("urn:spindle:plan:1", data) != nil {
		t.Fatalf("written plan is not valid: %s", data)
	}
}
