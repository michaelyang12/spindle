package cli

import (
	"bytes"
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/michaelyang12/spindle/internal/contract"
	"github.com/michaelyang12/spindle/internal/syncer"
)

var ansi = regexp.MustCompile("\x1b\\[[0-9;]*m")

func TestColorFor(t *testing.T) {
	env := func(kv ...string) func(string) string {
		return func(k string) string {
			for i := 0; i+1 < len(kv); i += 2 {
				if kv[i] == k {
					return kv[i+1]
				}
			}
			return ""
		}
	}
	var buf bytes.Buffer
	for i, tc := range []struct {
		env  func(string) string
		want bool
	}{
		{env(), false},
		{env("CLICOLOR_FORCE", "1"), true},
		{env("CLICOLOR_FORCE", "0"), false},
		{env("CLICOLOR_FORCE", "1", "NO_COLOR", "1"), false},
		{env("FORCE_COLOR", "1"), false},
	} {
		if got := colorFor(&buf, tc.env); got != tc.want {
			t.Errorf("case %d: colorFor = %v", i, got)
		}
	}
}

func TestTextWidth(t *testing.T) {
	for s, want := range map[string]int{
		"abc":                   3,
		"También":               7,
		"También":              7,
		"東京事変":                  8,
		"\x1b[1;36mbold\x1b[0m": 4,
		"":                      0,
	} {
		if got := textWidth(s); got != want {
			t.Errorf("textWidth(%q) = %d, want %d", s, got, want)
		}
	}
	if got := clipWidth("東京事変 - 群青日和", 7); got != "東京事…" || textWidth(got) != 7 {
		t.Errorf("clipWidth = %q", got)
	}
	if got := clipWidth("Kerala", 6); got != "Kerala" {
		t.Errorf("clipWidth kept = %q", got)
	}
	got := wrapText("4 liked songs (+4 new), 1 saved album (+1 new), 1 followed artist", 24)
	want := []string{"4 liked songs (+4 new),", "1 saved album (+1 new),", "1 followed artist"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("wrapText = %q", got)
	}
	if got := wrapText("abcdefghij", 4); strings.Join(got, "|") != "abcd|efgh|ij" {
		t.Errorf("wrapText long word = %q", got)
	}
}

func tableApp(width int, color bool) (*app, *bytes.Buffer) {
	var out bytes.Buffer
	return &app{stdout: &out, color: style{color}, width: width}, &out
}

func TestTablePlain(t *testing.T) {
	a, out := tableApp(0, false)
	long := strings.Repeat("word ", 20)
	a.printTable([]string{"ID", "NAME", "TRACKS", "LAST_ADDED", "EMPTY"}, [][]string{
		{"6aWdjOr3Bf3yLeNhHnXmV1", "東京事変", "3", "2026-10-03", ""},
		{"37i9dQZF1DXcBWIGoYBM5M", long, "120", "", ""},
	})
	got := out.String()
	want := "ID                      NAME                                              TRACKS  LAST ADDED\n" +
		"6aWdjOr3Bf3yLeNhHnXmV1  東京事変                                               3  2026-10-03\n" +
		"37i9dQZF1DXcBWIGoYBM5M  " + strings.TrimSpace(long[:47]) + "…     120\n"
	if got != want {
		t.Fatalf("plain table:\n%s\nwant:\n%s", got, want)
	}
	if ansi.MatchString(got) {
		t.Fatal("plain table has escapes")
	}
	out.Reset()
	a.printTable([]string{"id", "note"}, [][]string{{"1", ""}})
	if got := out.String(); got != "id  note\n 1\n" {
		t.Fatalf("a query's empty column was dropped: %q", got)
	}
}

func TestTableOnTerminal(t *testing.T) {
	a, out := tableApp(48, true)
	a.printTable([]string{"STEP", "RESULT", "COUNTS"}, [][]string{
		{"library", "ok", "4 liked songs (+4 new), 1 saved album (+1 new), 1 followed artist"},
		{"top", "error: Spotify is down", "nothing"},
	})
	got := out.String()
	if !strings.Contains(got, "\x1b[1mSTEP\x1b[0m") || !strings.Contains(got, "\x1b[32mok\x1b[0m") || !strings.Contains(got, "\x1b[31merror:") {
		t.Fatalf("no colour:\n%q", got)
	}
	lines := strings.Split(strings.TrimSuffix(ansi.ReplaceAllString(got, ""), "\n"), "\n")
	for _, l := range lines {
		if textWidth(l) > 48 {
			t.Errorf("line wider than the terminal: %q", l)
		}
	}
	if len(lines) < 4 || !strings.HasPrefix(lines[2], strings.Repeat(" ", strings.Index(lines[0], "COUNTS"))+"1 saved album") {
		t.Fatalf("counts did not wrap under their column:\n%s", strings.Join(lines, "\n"))
	}
}

func TestCountsText(t *testing.T) {
	for _, tc := range []struct {
		step   string
		counts map[string]int
		want   string
	}{
		{"library", map[string]int{"tracks": 4, "tracks_added": 4, "tracks_removed": 1, "albums": 1, "followed": 1}, "4 liked songs (+4 new, -1 removed), 1 saved album, 1 followed artist"},
		{"playlists", map[string]int{"playlists": 2, "playlists_updated": 1}, "2 playlists (1 updated)"},
		{"top", map[string]int{"top_captures": 1, "brand_new": 2}, "1 ranking changed, 2 brand new"},
		{"plays", map[string]int{}, ""},
	} {
		if got := countsText(tc.step, tc.counts); got != tc.want {
			t.Errorf("countsText(%s) = %q, want %q", tc.step, got, tc.want)
		}
	}
}

func TestSyncProgressLive(t *testing.T) {
	var buf bytes.Buffer
	p := &syncProgress{w: &buf, live: true}
	p.begin("library")
	p.Write([]byte("note: rate limited; waiting 2s\n"))
	p.end(syncer.StepResult{Step: "library", Counts: map[string]int{"tracks": 4}, Requests: contract.RequestCounts{Sent: 3},
		Duration: 1200 * time.Millisecond, Warnings: []syncer.Warning{{Message: "a playlist was skipped"}}})
	got := buf.String()
	final := "library    4 liked songs · 3 requests, 1.2s\n           warning: a playlist was skipped\n"
	if !strings.HasSuffix(got, "\r\x1b[K"+final) || !strings.Contains(got, "\r\x1b[Knote: rate limited; waiting 2s\n") {
		t.Fatalf("live progress = %q", got)
	}
	var plain bytes.Buffer
	p = &syncProgress{w: &plain}
	p.begin("top")
	p.end(syncer.StepResult{Step: "top", Err: errors.New("Spotify is down"), Duration: 2 * time.Millisecond})
	if got := plain.String(); got != "top        error: Spotify is down\n" {
		t.Fatalf("plain progress = %q", got)
	}
}
