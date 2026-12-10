package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/michaelyang12/spindle/internal/config"
	"github.com/michaelyang12/spindle/internal/fakespotify"
	"github.com/michaelyang12/spindle/internal/fsutil"
	"github.com/michaelyang12/spindle/internal/schedule"
	"github.com/michaelyang12/spindle/internal/store"
)

func TestAccountRenameOnMacOS(t *testing.T) {
	e := newCLI(t)
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("XDG_DATA_HOME", "")
	calls := e.fakeLaunchctl()
	e.login()
	e.seedLibrary()
	e.ok("sync")
	e.exe = writeExe(t, filepath.Join(e.home, "bin", "spindle"))
	e.ok("schedule", "install", "--every", "2h")
	e.ok("account", "use", "default")
	if err := config.SaveAccounts(e.base, config.Accounts{Current: "default", Schedule: "default"}); err != nil {
		t.Fatal(err)
	}
	review := filepath.Join(e.paths.DataDir, "plans", "job-x.json")
	db, err := store.Open(e.paths.DBFile())
	if err != nil {
		t.Fatal(err)
	}
	store.InsertPlanLog(context.Background(), db, &store.PlanLog{Action: "check", Hash: "h", Plan: "{}", File: review, Status: "ok", State: "{}"})
	db.Close()

	var res renameResult
	e.jsonOK(&res, "account", "rename", "default", "michael")
	mich := e.base.Account("michael")
	if res.From != "default" || res.To != "michael" || len(res.Moved) != 2 || !res.Saved || !res.Scheduled || res.Paths != 1 ||
		res.Schedule.Reinstalled != schedule.LabelFor("michael") || !res.Schedule.Legacy {
		t.Fatalf("rename = %+v", res)
	}
	if config.AccountExists(e.base, "default") || e.dbUser("michael") != fakespotify.MeID {
		t.Fatal("folders not moved")
	}
	saved, _ := config.LoadAccounts(e.base)
	if saved != (config.Accounts{Current: "michael", Schedule: "michael"}) {
		t.Fatalf("account.json = %+v", saved)
	}
	agents := filepath.Join(e.home, "Library", "LaunchAgents")
	if _, err := os.Stat(filepath.Join(agents, schedule.LabelFor("default")+".plist")); !os.IsNotExist(err) {
		t.Fatalf("old plist kept: %v", err)
	}
	job, err := schedule.ReadJob(filepath.Join(agents, schedule.LabelFor("michael")+".plist"))
	if err != nil || strings.Join(job.Args, " ") != "tick --account michael --quiet --backup" || job.LogPath != mich.LogFile() || job.Interval.Hours() != 2 {
		t.Fatalf("new job = %+v, %v", job, err)
	}
	// The old job came down before the folders moved.
	bootout, bootstrap := -1, -1
	for i, c := range *calls {
		if c == "bootout gui/501/"+schedule.LabelFor("default") {
			bootout = i
		}
		if strings.HasPrefix(c, "bootstrap") && strings.Contains(c, ".michael.plist") {
			bootstrap = i
		}
	}
	if bootout < 0 || bootstrap < bootout {
		t.Fatalf("launchctl calls = %v", *calls)
	}
	var log struct{ Items []store.PlanLogEntry }
	e.jsonOK(&log, "plan", "log")
	if log.Items[0].File != filepath.Join(mich.DataDir, "plans", "job-x.json") {
		t.Fatalf("stored path = %q", log.Items[0].File)
	}
	e.ok("sync")

	if ej := e.errJSON("account", "rename", "michael", "michael"); ej.Code != exitUsage {
		t.Fatalf("rename onto itself: %+v", ej)
	}
	e.loginAccount("sam")
	if ej := e.errJSON("account", "rename", "michael", "sam"); ej.Code != exitUsage || !strings.Contains(ej.Error, "already exists") {
		t.Fatalf("rename onto an account: %+v", ej)
	}
	if ej := e.errJSON("account", "rename", "nobody", "x"); ej.Code != exitNotFound {
		t.Fatalf("rename of no account: %+v", ej)
	}
	if ej := e.errJSON("account", "rename", "sam", "Bad Name"); ej.Code != exitUsage {
		t.Fatalf("bad name: %+v", ej)
	}
	old := lockWait
	lockWait = 0
	t.Cleanup(func() { lockWait = old })
	unlock, err := fsutil.Lock(context.Background(), e.base.Account("sam").SyncLock(), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	if ej := e.errJSON("account", "rename", "sam", "samuel"); ej.Code != exitRateLimit {
		t.Fatalf("rename while busy: %+v", ej)
	}
	if !config.AccountExists(e.base, "sam") {
		t.Fatal("moved while busy")
	}
}

func TestAccountRenameOnLinux(t *testing.T) {
	e := newCLI(t)
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("XDG_DATA_HOME", "")
	e.goos = "linux"
	e.exe = writeExe(t, filepath.Join(e.home, "bin", "spindle"))
	e.loginAccount("sam")
	var res renameResult
	e.jsonOK(&res, "account", "rename", "sam", "samuel")
	line := "0 * * * * " + e.exe + " tick --account samuel --quiet --backup >> " + e.base.Account("samuel").LogFile() + " 2>&1"
	fix := "crontab -l 2>/dev/null | grep -qF -e ' tick --account sam --quiet --backup' && (crontab -l | grep -vF -e ' tick --account sam --quiet --backup'; echo '" + line + "') | crontab -"
	if res.Schedule.NewLine != line || res.Schedule.Fix != fix || res.Schedule.Reinstalled != "" || res.Saved {
		t.Fatalf("rename = %+v", res.Schedule)
	}
	out := e.ok("account", "rename", "samuel", "sam")
	if !strings.Contains(out, "If you installed its cron line") || !strings.Contains(out, "grep -qF -e ' tick --account samuel") {
		t.Fatalf("text output:\n%s", out)
	}
	if _, err := os.Stat(e.base.Account("sam").TokenFile()); err != nil {
		t.Fatal(err)
	}
}
