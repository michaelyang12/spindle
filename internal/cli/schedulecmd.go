package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/michaelyang12/spindle/internal/config"
	"github.com/michaelyang12/spindle/internal/schedule"
	"github.com/michaelyang12/spindle/internal/spotify"
)

// legacyScheduledArgs is what spindle's scheduled job ran before accounts:
// it names no account, so it runs the account account.json records for it.
var legacyScheduledArgs = []string{"tick", "--quiet", "--backup"}

// scheduledArgs is what an account's scheduled job runs: sync, then due
// jobs. Naming the account right after the command keeps each account's
// crontab line distinct (see cronMarkers).
func scheduledArgs(account string) []string {
	return []string{"tick", "--account", account, "--quiet", "--backup"}
}

func (a *app) scheduleCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "schedule",
		Short: "Run sync, then due jobs (and the daily backup), every hour in the background (macOS launchd)",
		Long: `Each account has its own scheduled job, which names the account: pass
--account to install, check or remove another account's. A job installed by
a spindle before accounts names none and runs the account spindle moved the
old files into; installing for that account replaces it.`,
	}
	cmd.AddCommand(a.scheduleInstallCmd(), a.scheduleUninstallCmd(), a.scheduleStatusCmd())
	return cmd
}

// ownsLegacyJob reports whether the account is the one a scheduled job
// naming no account (installed before accounts) runs.
func (a *app) ownsLegacyJob() bool {
	saved, err := config.LoadAccounts(a.base)
	return err == nil && saved.Schedule != "" && saved.Schedule == a.account.Name
}

// cronMarkers identify the account's spindle lines in a crontab: its own,
// and for the account that owns them, the lines earlier versions gave
// (tick or sync with --quiet --backup and no account). Account names allow
// no spaces, so one account's marker never matches another's line.
func (a *app) cronMarkers() []string {
	out := []string{" " + strings.Join(scheduledArgs(a.account.Name), " ")}
	if a.ownsLegacyJob() {
		out = append(out, " "+strings.Join(legacyScheduledArgs, " "), " sync --quiet --backup")
	}
	return out
}

// cronFilter is the grep that drops the account's spindle lines from a
// crontab.
func (a *app) cronFilter() string {
	parts := []string{"grep -vF"}
	for _, m := range a.cronMarkers() {
		parts = append(parts, "-e "+shellQuote(m))
	}
	return strings.Join(parts, " ")
}

// cronInstallFix is the command that installs line, replacing the
// account's earlier lines.
func (a *app) cronInstallFix(line string) string {
	return "(crontab -l 2>/dev/null | " + a.cronFilter() + "; echo " + shellQuote(line) + ") | crontab -"
}

func (a *app) requireLaunchd() (*schedule.Launchd, error) {
	if a.goos != "darwin" {
		line, err := a.cronLine()
		if err != nil {
			return nil, err
		}
		return nil, &cliError{
			err:  fmt.Errorf("spindle schedule uses launchd and only works on macOS (this is %s)", a.goos),
			fix:  a.cronInstallFix(line),
			note: "the fix adds an hourly cron job instead (replacing any earlier spindle line of this account): " + line,
			code: exitUnsupported,
		}
	}
	return a.launchd()
}

// cronLine is the crontab entry equivalent to the launchd job. cron runs
// with a minimal PATH and environment, so the binary path is absolute and
// the XDG variables in effect are passed on; cron reads % as a newline.
func (a *app) cronLine() (string, error) {
	return a.cronLineFor(a.account.Name, a.paths)
}

// cronLineFor is the crontab entry of the named account, whose paths are p.
func (a *app) cronLineFor(account string, p config.Paths) (string, error) {
	exe, err := a.executable()
	if err != nil {
		return "", err
	}
	program, err := checkProgram(schedule.ResolveProgram(exe))
	if err != nil {
		return "", err
	}
	parts := []string{"0 * * * *"}
	for _, k := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME"} {
		if v := os.Getenv(k); v != "" {
			parts = append(parts, k+"="+shellQuote(v))
		}
	}
	parts = append(parts, shellQuote(program))
	parts = append(parts, scheduledArgs(account)...)
	parts = append(parts, ">>", shellQuote(p.LogFile()), "2>&1")
	return strings.ReplaceAll(strings.Join(parts, " "), "%", `\%`), nil
}

// checkProgram makes sure launchd can start program: an absolute path to an
// executable that is not a temporary build (go run deletes its binary).
func checkProgram(program string) (string, error) {
	abs, err := filepath.Abs(program)
	if err != nil {
		return "", err
	}
	fix := "spindle schedule install --program <path of an installed spindle binary>"
	fi, err := os.Stat(abs)
	if err != nil {
		return "", &cliError{err: fmt.Errorf("program %s: %w", abs, err), fix: fix, code: exitUsage}
	}
	if fi.IsDir() || fi.Mode().Perm()&0o111 == 0 {
		return "", &cliError{err: fmt.Errorf("program %s is not an executable file", abs), fix: fix, code: exitUsage}
	}
	if strings.Contains(abs, string(filepath.Separator)+"go-build") {
		return "", &cliError{err: fmt.Errorf("program %s is a temporary build that will be deleted", abs), fix: fix,
			note: "install spindle first (go install, or brew install), or pass the path of a built binary", code: exitUsage}
	}
	return abs, nil
}

// xdgEnv is the XDG variables in effect, which the job must see too.
func xdgEnv() map[string]string {
	env := map[string]string{}
	for _, k := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME"} {
		if v := os.Getenv(k); v != "" {
			env[k] = v
		}
	}
	return env
}

func (a *app) scheduleInstallCmd() *cobra.Command {
	var every time.Duration
	var program string
	cmd := &cobra.Command{
		Use:   "install",
		Short: "Install (or update) the account's launchd job that runs: spindle tick --account <name> --quiet --backup",
		Long: `Installs a per-user LaunchAgent that runs "spindle tick --account <name> --quiet
--backup" for the account every hour and at login (so the first run starts
right away). Warnings and failures are appended to the account's sync log;
check them with spindle schedule status or spindle sync status. A job of a
spindle before accounts that ran this account is replaced.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			l, err := a.requireLaunchd()
			if err != nil {
				return err
			}
			if every < 15*time.Minute {
				return usageError(cmd, errors.New("--every must be at least 15m"))
			}
			if err := a.checkUnattended(); err != nil {
				return err
			}
			if program == "" {
				exe, err := a.executable()
				if err != nil {
					return err
				}
				program = schedule.ResolveProgram(exe)
			}
			if program, err = checkProgram(program); err != nil {
				return err
			}
			if err := os.MkdirAll(a.paths.DataDir, 0o700); err != nil {
				return err
			}
			args := scheduledArgs(a.account.Name)
			job := schedule.Job{Program: program, Args: args, Interval: every, LogPath: a.paths.LogFile(), Env: xdgEnv()}
			if err := l.Install(job); err != nil {
				return err
			}
			replaced, err := a.removeLegacyJob()
			if err != nil {
				return err
			}
			st := l.Status()
			if a.jsonOut {
				return a.writeJSON(map[string]any{"account": a.account.Name, "installed": true, "program": program, "args": args,
					"every": every.String(), "log": a.paths.LogFile(), "status": st, "replaced_legacy_job": replaced})
			}
			legacy := ""
			if replaced {
				legacy = "removed the job of an earlier spindle (" + schedule.Label + ")"
			}
			a.printFields(
				"account", a.account.Name,
				"installed", l.PlistPath(),
				"runs", program+" "+strings.Join(args, " "),
				"every", every.String()+" and at login",
				"log", a.paths.LogFile(),
				"replaced", legacy,
			)
			fmt.Fprintf(a.stdout, "\n%s check it with: %s\n", a.color.green("The first run has started;"), a.color.command(a.withAccount("spindle sync status")))
			return nil
		},
	}
	cmd.Flags().DurationVar(&every, "every", time.Hour, "how often to sync (at least 15m)")
	cmd.Flags().StringVar(&program, "program", "", "path of the spindle binary to run (default: this one)")
	return cmd
}

// legacyLaunchd is the job of a spindle before accounts, when this account
// is the one it runs; nil otherwise.
func (a *app) legacyLaunchd() (*schedule.Launchd, error) {
	if !a.ownsLegacyJob() || a.newLaunchd == nil {
		return nil, nil
	}
	l, err := a.newLaunchd()
	if err != nil {
		return nil, err
	}
	l.Label = schedule.Label
	return l, nil
}

// removeLegacyJob uninstalls the job of a spindle before accounts if it runs
// this account, and reports whether there was one.
func (a *app) removeLegacyJob() (bool, error) {
	l, err := a.legacyLaunchd()
	if l == nil || err != nil {
		return false, err
	}
	return l.Uninstall()
}

// scheduleStatus describes the account's launchd job, or the job of a
// spindle before accounts that runs it when it has none of its own.
func (a *app) scheduleStatus() (st schedule.Status, legacy bool, err error) {
	l, err := a.launchd()
	if err != nil {
		return st, false, err
	}
	st = l.Status()
	if st.Installed || st.Loaded {
		return st, false, nil
	}
	old, err := a.legacyLaunchd()
	if old == nil || err != nil {
		return st, false, err
	}
	if ost := old.Status(); ost.Installed || ost.Loaded {
		return ost, true, nil
	}
	return st, false, nil
}

// checkUnattended makes sure a background sync can authenticate: the client
// ID must come from a config file (the job does not see the shell's
// environment) and a login token must exist.
func (a *app) checkUnattended() error {
	c, _, err := a.configFile()
	if err != nil {
		return err
	}
	if c.ClientID == "" {
		note := ""
		if os.Getenv("SPINDLE_CLIENT_ID") != "" {
			note = "SPINDLE_CLIENT_ID is set in this shell, but the scheduled job does not inherit it"
		}
		return &cliError{err: spotify.ErrNoClientID, fix: "spindle config set client_id <client ID of your Spotify app>", note: note, code: exitAuth}
	}
	if _, err := spotify.LoadToken(a.paths.TokenFile()); err != nil {
		return err
	}
	return nil
}

func (a *app) scheduleUninstallCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "uninstall",
		Short: "Stop and remove the account's launchd job",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if a.goos != "darwin" {
				return &cliError{
					err:  fmt.Errorf("spindle schedule uses launchd, which %s does not have, so there is no job to uninstall", a.goos),
					fix:  "crontab -l | " + a.cronFilter() + " | crontab -",
					note: "the fix removes this account's spindle cron line, if you added one",
					code: exitUnsupported,
				}
			}
			l, err := a.launchd()
			if err != nil {
				return err
			}
			removed, err := l.Uninstall()
			if err != nil {
				return err
			}
			legacy, err := a.removeLegacyJob()
			if err != nil {
				return err
			}
			removed = removed || legacy
			if a.jsonOut {
				return a.writeJSON(map[string]any{"account": a.account.Name, "removed": removed})
			}
			if removed {
				fmt.Fprintf(a.stdout, "Removed account %s's scheduled sync.\n", a.account.Name)
			} else {
				fmt.Fprintf(a.stdout, "Account %s had no scheduled sync installed.\n", a.account.Name)
			}
			return nil
		},
	}
}

func (a *app) scheduleStatusCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show whether the account's launchd job is installed and how its last run went",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if a.goos != "darwin" {
				line, err := a.cronLine()
				if err != nil {
					return err
				}
				if a.jsonOut {
					return a.writeJSON(map[string]any{"account": a.account.Name, "supported": false, "schedule": nil, "cron_line": line, "log": a.paths.LogFile()})
				}
				a.printFields(
					"account", a.account.Name,
					"schedule", "not supported on "+a.goos+" (launchd is macOS only)",
					"cron line", line,
					"log", a.paths.LogFile(),
				)
				return nil
			}
			st, legacy, err := a.scheduleStatus()
			if err != nil {
				return err
			}
			if a.jsonOut {
				return a.writeJSON(map[string]any{"account": a.account.Name, "supported": true, "schedule": st, "legacy": legacy, "log": a.paths.LogFile()})
			}
			plist := ""
			if st.Installed {
				plist = st.Plist
			}
			a.printFields(
				"account", a.account.Name,
				"schedule", st.Summary(),
				"plist", plist,
				"program", st.Program,
				"state", st.State,
				"log", a.paths.LogFile(),
			)
			if legacy {
				a.warn("this job was installed by a spindle before accounts and still logs to its old place; %s replaces it",
					a.color.command("spindle schedule install --account "+a.account.Name))
			}
			if st.LastExitCode != "" && st.LastExitCode != "0" && st.LastExitCode != "(never exited)" {
				fmt.Fprintf(a.stdout, "\n%s see the log above or run: %s\n", a.color.red("The last run failed;"), a.color.command(a.withAccount("spindle sync status")))
			}
			return nil
		},
	}
}
