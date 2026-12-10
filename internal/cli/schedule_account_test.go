package cli

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/michaelyang12/spindle/internal/config"
	"github.com/michaelyang12/spindle/internal/schedule"
)

func TestScheduleIsPerAccountOnMacOS(t *testing.T) {
	e := newCLI(t)
	t.Setenv(config.AccountEnv, "")
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("XDG_DATA_HOME", "")
	e.launchctl = func(args ...string) ([]byte, error) {
		if args[0] == "print" {
			return nil, errors.New("exit status 113")
		}
		return nil, nil
	}
	e.login()
	e.loginAccount("sam")
	e.exe = writeExe(t, filepath.Join(e.home, "bin", "spindle"))
	agents := filepath.Join(e.home, "Library", "LaunchAgents")

	var res struct {
		Account string   `json:"account"`
		Args    []string `json:"args"`
		Log     string   `json:"log"`
	}
	e.jsonOK(&res, "schedule", "install")
	if res.Account != "default" || strings.Join(res.Args, " ") != "tick --quiet --backup" || res.Log != e.paths.LogFile() {
		t.Fatalf("default install = %+v", res)
	}
	// sam has no client_id of its own: the default account's serves it.
	e.jsonOK(&res, "schedule", "install", "--account", "sam")
	sam := e.paths.Account("sam")
	if res.Account != "sam" || strings.Join(res.Args, " ") != "tick --account sam --quiet --backup" || res.Log != sam.LogFile() {
		t.Fatalf("sam install = %+v", res)
	}
	samPlist, err := os.ReadFile(filepath.Join(agents, schedule.Label+".sam.plist"))
	if err != nil || !strings.Contains(string(samPlist), "<string>--account</string>\n\t\t<string>sam</string>") ||
		!strings.Contains(string(samPlist), sam.LogFile()) {
		t.Fatalf("sam's plist: %v\n%s", err, samPlist)
	}
	defPlist, err := os.ReadFile(filepath.Join(agents, schedule.Label+".plist"))
	if err != nil || strings.Contains(string(defPlist), "--account") || !strings.Contains(string(defPlist), e.paths.LogFile()) {
		t.Fatalf("default plist: %v\n%s", err, defPlist)
	}
	var st struct {
		Account  string          `json:"account"`
		Schedule schedule.Status `json:"schedule"`
	}
	e.jsonOK(&st, "schedule", "status", "--account", "sam")
	if st.Account != "sam" || !st.Schedule.Installed || st.Schedule.Plist != filepath.Join(agents, schedule.Label+".sam.plist") {
		t.Fatalf("sam status = %+v", st)
	}
	e.ok("schedule", "uninstall", "--account", "sam")
	if _, err := os.Stat(filepath.Join(agents, schedule.Label+".plist")); err != nil {
		t.Fatalf("removing sam's job removed the default one: %v", err)
	}
	e.jsonOK(&st, "schedule", "status")
	if st.Account != "default" || !st.Schedule.Installed {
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
	t.Setenv(config.AccountEnv, "")
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("XDG_DATA_HOME", "")
	e.goos = "linux"
	e.exe = writeExe(t, filepath.Join(e.home, "bin", "spindle"))
	r := e.fail("schedule", "install", "--account", "sam")
	sam := e.paths.Account("sam")
	line := "0 * * * * " + e.exe + " tick --account sam --quiet --backup >> " + sam.LogFile() + " 2>&1"
	if r.code != exitUnsupported || !strings.Contains(r.stderr, line) ||
		!strings.Contains(r.stderr, "fix: (crontab -l 2>/dev/null | grep -vF -e ' tick --account sam --quiet --backup'; echo") {
		t.Fatalf("sam's cron install: %s", r.stderr)
	}
	if r := e.fail("schedule", "uninstall", "--account", "sam"); !strings.Contains(r.stderr, "fix: crontab -l | grep -vF -e ' tick --account sam --quiet --backup' | crontab -") {
		t.Fatalf("sam's cron uninstall: %s", r.stderr)
	}

	crontab := []string{
		"0 * * * * /bin/spindle tick --quiet --backup >> /d/sync.log 2>&1",
		"0 * * * * /bin/spindle sync --quiet --backup >> /d/sync.log 2>&1",
		"0 * * * * /bin/spindle tick --account sam --quiet --backup >> /d/accounts/sam/sync.log 2>&1",
		"0 * * * * /bin/spindle tick --account samantha --quiet --backup >> /d/accounts/samantha/sync.log 2>&1",
		"30 2 * * * backup-home",
	}
	markers := func(name string) []string {
		return (&app{account: config.Selection{Name: name}}).cronMarkers()
	}
	// The default account's filter still finds lines installed before
	// accounts, and leaves other accounts' alone.
	if got := grepVF(crontab, markers("default")); !slices.Equal(got, crontab[2:]) {
		t.Fatalf("default filter kept %q", got)
	}
	if got := grepVF(crontab, markers("sam")); !slices.Equal(got, append(slices.Clone(crontab[:2]), crontab[3:]...)) {
		t.Fatalf("sam filter kept %q", got)
	}
}
