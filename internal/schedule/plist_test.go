package schedule

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestReadJobRoundTrips(t *testing.T) {
	want := Job{
		Label:    LabelFor("sam"),
		Program:  "/Users/a&b/bin/spindle",
		Args:     []string{"tick", "--account", "sam", "--quiet", "--backup"},
		Interval: 2 * time.Hour,
		LogPath:  "/Users/a&b/.local/share/spindle/accounts/sam/sync.log",
		Env:      map[string]string{"XDG_DATA_HOME": "/d <x>", "A": "1"},
	}
	path := filepath.Join(t.TempDir(), "job.plist")
	if err := os.WriteFile(path, Plist(want), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := ReadJob(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.Label != want.Label || got.Program != want.Program || strings.Join(got.Args, " ") != strings.Join(want.Args, " ") ||
		got.Interval != want.Interval || got.LogPath != want.LogPath || len(got.Env) != 2 || got.Env["XDG_DATA_HOME"] != "/d <x>" {
		t.Fatalf("read back %+v", got)
	}
	if _, err := ReadJob(filepath.Join(t.TempDir(), "none.plist")); err == nil {
		t.Fatal("a missing plist read")
	}
}
