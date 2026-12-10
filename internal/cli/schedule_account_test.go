package cli

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/michaelyang12/spindle/internal/config"
	"github.com/michaelyang12/spindle/internal/schedule"
)

// fakeLaunchctl records launchctl calls and which labels are loaded.
func (e *cliEnv) fakeLaunchctl() *[]string {
	var calls []string
	loaded := map[string]bool{}
	e.launchctl = func(args ...string) ([]byte, error) {
		calls = append(calls, strings.Join(args, " "))
		target := args[len(args)-1]
		switch args[0] {
		case "bootstrap":
			loaded[strings.TrimSuffix(filepath.Base(target), ".plist")] = true
		case "bootout":
			delete(loaded, filepath.Base(target))
		case "print":
			if !loaded[filepath.Base(target)] {
				return nil, os.ErrNotExist
			}
			return []byte("state = not running\nruns = 1\nlast exit code = 0\n"), nil
		}
		return nil, nil
	}
	return &calls
}

func TestScheduleIsPerAccountOnMacOS(t *testing.T) {
	e := newCLI(t)
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("XDG_DATA_HOME", "")
	e.fakeLaunchctl()
	e.login()
	e.loginAccount("sam")
	e.exe = writeExe(t, filepath.Join(e.home, "bin", "spindle"))
	agents := filepath.Join(e.home, "Library", "LaunchAgents")
	// The job of a spindle before accounts, which runs the default account.
	legacy := filepath.Join(agents, schedule.Label+".plist")
	if err := os.MkdirAll(agents, 0o755); err != nil {
		t.Fatal(err)
	}
	old := schedule.Job{Label: schedule.Label, Program: e.exe, Args: legacyScheduledArgs, Interval: time.Hour, LogPath: filepath.Join(e.base.DataDir, "sync.log")}
	if err := os.WriteFile(legacy, schedule.Plist(old), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := config.SaveAccounts(e.base, config.Accounts{Schedule: "default"}); err != nil {
		t.Fatal(err)
	}
	var st struct {
		Account  string          `json:"account"`
		Legacy   bool            `json:"legacy"`
		Schedule schedule.Status `json:"schedule"`
	}
	e.jsonOK(&st, "schedule", "status", "--account", "default")
	if !st.Legacy || !st.Schedule.Installed || st.Schedule.Plist != legacy {
		t.Fatalf("legacy job not recognized: %+v", st)
	}
	e.jsonOK(&st, "schedule", "status", "--account", "sam")
	if st.Legacy || st.Schedule.Installed {
		t.Fatalf("sam claims the legacy job: %+v", st)
	}

	var res struct {
		Account  string   `json:"account"`
		Args     []string `json:"args"`
		Log      string   `json:"log"`
		Replaced bool     `json:"replaced_legacy_job"`
	}
	e.jsonOK(&res, "schedule", "install", "--account", "default")
	if res.Account != "default" || strings.Join(res.Args, " ") != "tick --account default --quiet --backup" || res.Log != e.paths.LogFile() || !res.Replaced {
		t.Fatalf("default install = %+v", res)
	}
	if _, err := os.Stat(legacy); !os.IsNotExist(err) {
		t.Fatalf("legacy plist kept: %v", err)
	}
	e.jsonOK(&res, "schedule", "install", "--account", "sam")
	sam := e.base.Account("sam")
	if strings.Join(res.Args, " ") != "tick --account sam --quiet --backup" || res.Log != sam.LogFile() || res.Replaced {
		t.Fatalf("sam install = %+v", res)
	}
	samPlist, err := os.ReadFile(filepath.Join(agents, schedule.LabelFor("sam")+".plist"))
	if err != nil || !strings.Contains(string(samPlist), "<string>--account</string>\n\t\t<string>sam</string>") || !strings.Contains(string(samPlist), sam.LogFile()) {
		t.Fatalf("sam's plist: %v\n%s", err, samPlist)
	}
	e.ok("schedule", "uninstall", "--account", "sam")
	if _, err := os.Stat(filepath.Join(agents, schedule.LabelFor("default")+".plist")); err != nil {
		t.Fatalf("removing sam's job removed the default one: %v", err)
	}
	e.jsonOK(&st, "schedule", "status", "--account", "default")
	if st.Account != "default" || st.Legacy || !st.Schedule.Installed {
		t.Fatalf("default status = %+v", st)
	}
}

// grepVF keeps the lines containing none of the markers, as grep -vF does.
func grepVF(lines, markers []string) []string {
	var kept []string
	for _, l := range lines {
		if !slices.ContainsFunc(markers, func(m string) bool { return strings.Contains(l, m) }) {
			kept = append(kept, l)
		}
	}
	return kept
}

func TestCronLinesArePerAccount(t *testing.T) {
	e := newCLI(t)
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("XDG_DATA_HOME", "")
	e.goos = "linux"
	e.exe = writeExe(t, filepath.Join(e.home, "bin", "spindle"))
	e.loginAccount("default")
	e.loginAccount("sam")
	if err := config.SaveAccounts(e.base, config.Accounts{Schedule: "default"}); err != nil {
		t.Fatal(err)
	}
	r := e.fail("schedule", "install", "--account", "sam")
	sam := e.base.Account("sam")
	line := "0 * * * * " + e.exe + " tick --account sam --quiet --backup >> " + sam.LogFile() + " 2>&1"
	if r.code != exitUnsupported || !strings.Contains(r.stderr, line) ||
		!strings.Contains(r.stderr, "fix: (crontab -l 2>/dev/null | grep -vF -e ' tick --account sam --quiet --backup'; echo") {
		t.Fatalf("sam's cron install: %s", r.stderr)
	}
	// The account that owns the lines of earlier versions replaces them.
	r = e.fail("schedule", "uninstall", "--account", "default")
	if !strings.Contains(r.stderr, "fix: crontab -l | grep -vF -e ' tick --account default --quiet --backup' -e ' tick --quiet --backup' -e ' sync --quiet --backup' | crontab -") {
		t.Fatalf("default's cron uninstall: %s", r.stderr)
	}

	crontab := []string{
		"0 * * * * /bin/spindle tick --quiet --backup >> /d/sync.log 2>&1",
		"0 * * * * /bin/spindle sync --quiet --backup >> /d/sync.log 2>&1",
		"0 * * * * /bin/spindle tick --account default --quiet --backup >> /d/accounts/default/sync.log 2>&1",
		"0 * * * * /bin/spindle tick --account sam --quiet --backup >> /d/accounts/sam/sync.log 2>&1",
		"0 * * * * /bin/spindle tick --account samantha --quiet --backup >> /d/accounts/samantha/sync.log 2>&1",
		"30 2 * * * backup-home",
	}
	markers := func(name string) []string {
		return (&app{base: e.base, account: config.Selection{Name: name}}).cronMarkers()
	}
	if got := grepVF(crontab, markers("default")); !slices.Equal(got, crontab[3:]) {
		t.Fatalf("default filter kept %q", got)
	}
	want := append(slices.Clone(crontab[:3]), crontab[4:]...)
	if got := grepVF(crontab, markers("sam")); !slices.Equal(got, want) {
		t.Fatalf("sam filter kept %q", got)
	}
}
