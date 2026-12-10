package schedule

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type fakeLaunchctl struct {
	calls     []string
	loaded    bool
	failBoots int
}

func (f *fakeLaunchctl) run(args ...string) ([]byte, error) {
	f.calls = append(f.calls, strings.Join(args, " "))
	switch args[0] {
	case "bootout":
		if !f.loaded {
			return []byte("Boot-out failed: 3: No such process"), errors.New("exit status 3")
		}
		f.loaded = false
	case "bootstrap":
		if f.failBoots > 0 {
			f.failBoots--
			return []byte("Bootstrap failed: 5: Input/output error"), errors.New("exit status 5")
		}
		f.loaded = true
	case "print":
		if !f.loaded {
			return []byte("Could not find service"), errors.New("exit status 113")
		}
		return []byte(`gui/501/` + Label + ` = {
	active count = 0
	state = not running
	program = /opt/homebrew/bin/spindle
	runs = 4
	last exit code = 0
	run interval = 3600 seconds
	endpoints = {
		state = active
	}
}`), nil
	}
	return nil, nil
}

func newTestLaunchd(t *testing.T) (*Launchd, *fakeLaunchctl) {
	f := &fakeLaunchctl{}
	return &Launchd{Home: t.TempDir(), UID: 501, Run: f.run, Sleep: func(time.Duration) {}}, f
}

func TestPlistEscapesAndRenders(t *testing.T) {
	p := string(Plist(Job{
		Program:  "/Users/a&b/bin/spindle",
		Args:     []string{"sync", "--quiet"},
		Interval: time.Hour,
		LogPath:  "/tmp/<log>",
		Env:      map[string]string{"XDG_DATA_HOME": "/d", "A": "1"},
	}))
	for _, want := range []string{
		"<string>/Users/a&amp;b/bin/spindle</string>",
		"<string>--quiet</string>",
		"<integer>3600</integer>",
		"<string>/tmp/&lt;log&gt;</string>",
		"<key>A</key>\n\t\t<string>1</string>\n\t\t<key>XDG_DATA_HOME</key>",
	} {
		if !strings.Contains(p, want) {
			t.Errorf("plist missing %q:\n%s", want, p)
		}
	}
}

func TestInstallStatusUninstall(t *testing.T) {
	l, f := newTestLaunchd(t)
	if st := l.Status(); st.Installed || st.Loaded {
		t.Fatalf("status before install = %+v", st)
	}
	f.failBoots = 2
	if err := l.Install(Job{Program: "/bin/spindle", Interval: time.Hour}); err != nil {
		t.Fatal(err)
	}
	st := l.Status()
	if !st.Installed || !st.Loaded || st.State != "not running" || st.LastExitCode != "0" || st.Runs != "4" || st.RunInterval != "3600 seconds" {
		t.Fatalf("status = %+v", st)
	}
	if f.calls[1] != "bootout gui/501/"+Label || f.calls[2] != "bootstrap gui/501 "+l.PlistPath() || len(f.calls) != 6 {
		t.Fatalf("calls = %v", f.calls)
	}
	// Reinstalling replaces the loaded job.
	if err := l.Install(Job{Program: "/bin/spindle", Interval: 2 * time.Hour}); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(l.PlistPath())
	if !strings.Contains(string(data), "<integer>7200</integer>") {
		t.Fatal("plist not rewritten")
	}
	removed, err := l.Uninstall()
	if err != nil || !removed {
		t.Fatalf("uninstall = %v, %v", removed, err)
	}
	if st := l.Status(); st.Installed || st.Loaded {
		t.Fatalf("status after uninstall = %+v", st)
	}
	if removed, err := l.Uninstall(); err != nil || removed {
		t.Fatalf("second uninstall = %v, %v", removed, err)
	}
}

func TestAccountsHaveTheirOwnJobs(t *testing.T) {
	if LabelFor("default") != Label+".default" || LabelFor("sam") != Label+".sam" {
		t.Fatalf("labels: %q %q", LabelFor("default"), LabelFor("sam"))
	}
	// def is the job of a version before accounts (label Label).
	def, f := newTestLaunchd(t)
	sam := &Launchd{Home: def.Home, UID: 501, Run: f.run, Sleep: func(time.Duration) {}, Label: LabelFor("sam")}
	if def.PlistPath() != filepath.Join(def.Home, "Library", "LaunchAgents", Label+".plist") || sam.PlistPath() == def.PlistPath() {
		t.Fatalf("plists: %s %s", def.PlistPath(), sam.PlistPath())
	}
	if err := def.Install(Job{Program: "/bin/spindle", Interval: time.Hour}); err != nil {
		t.Fatal(err)
	}
	if err := sam.Install(Job{Program: "/bin/spindle", Args: []string{"tick", "--account", "sam"}, Interval: time.Hour}); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(sam.PlistPath())
	if !strings.Contains(string(data), "<string>"+Label+".sam</string>") || !strings.Contains(string(data), "<string>sam</string>") {
		t.Fatalf("sam's plist:\n%s", data)
	}
	if f.calls[len(f.calls)-2] != "bootout gui/501/"+Label+".sam" {
		t.Fatalf("calls = %v", f.calls)
	}
	if removed, err := sam.Uninstall(); err != nil || !removed {
		t.Fatalf("uninstall sam = %v, %v", removed, err)
	}
	if _, err := os.Stat(def.PlistPath()); err != nil {
		t.Fatalf("uninstalling sam's job removed the default one: %v", err)
	}
}

func TestInstallReportsBootstrapFailure(t *testing.T) {
	l, f := newTestLaunchd(t)
	f.failBoots = 25
	err := l.Install(Job{Program: "/bin/spindle", Interval: time.Hour})
	if err == nil || !strings.Contains(err.Error(), "Input/output error") {
		t.Fatalf("err = %v", err)
	}
}

func TestResolveProgramPrefersBrewLink(t *testing.T) {
	prefix := t.TempDir()
	cellar := filepath.Join(prefix, "Cellar", "spindle", "1.2.0", "bin", "spindle")
	if got := ResolveProgram(cellar); got != cellar {
		t.Fatalf("without link: %s", got)
	}
	os.MkdirAll(filepath.Join(prefix, "bin"), 0o755)
	os.WriteFile(filepath.Join(prefix, "bin", "spindle"), nil, 0o755)
	if got := ResolveProgram(cellar); got != filepath.Join(prefix, "bin", "spindle") {
		t.Fatalf("with link: %s", got)
	}
	cask := filepath.Join(prefix, "Caskroom", "spindle", "1.2.0", "spindle")
	if got := ResolveProgram(cask); got != filepath.Join(prefix, "bin", "spindle") {
		t.Fatalf("cask: %s", got)
	}
	if got := ResolveProgram("/usr/local/bin/spindle"); got != "/usr/local/bin/spindle" {
		t.Fatal(got)
	}
}
