package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/michaelyang12/spindle/internal/config"
	"github.com/michaelyang12/spindle/internal/schedule"
	"github.com/michaelyang12/spindle/internal/spotify"
)

// defaultScheduledArgs is what the default account's scheduled job runs:
// sync, then due jobs.
var defaultScheduledArgs = []string{"tick", "--quiet", "--backup"}

// scheduledArgs is what the account's scheduled job runs. Other accounts
// name themselves right after the command, which also keeps each account's
// crontab line distinct from the default one's (see cronMarkers).
func (a *app) scheduledArgs() []string {
	if a.account.Name == "" || a.account.Name == config.DefaultAccount {
		return slices.Clone(defaultScheduledArgs)
	}
	return []string{"tick", "--account", a.account.Name, "--quiet", "--backup"}
}

func (a *app) scheduleCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "schedule",
		Short: "Run sync, then due jobs (and the daily backup), every hour in the background (macOS launchd)",
		Long: `Each account has its own scheduled job: pass --account to install, check or
remove another account's. Jobs run the account they were installed for,
whatever spindle account use later saves.`,
	}
	cmd.AddCommand(a.scheduleInstallCmd(), a.scheduleUninstallCmd(), a.scheduleStatusCmd())
	return cmd
}

// cronMarkers identify the account's spindle lines in a crontab. For the
// default account: the current line and the sync-only line earlier versions
// gave; neither matches another account's line, whose command is followed
// by --account <name>.
func (a *app) cronMarkers() []string {
	args := a.scheduledArgs()
	if slices.Equal(args, defaultScheduledArgs) {
		return []string{" " + strings.Join(args, " "), " sync --quiet --backup"}
	}
	return []string{" " + strings.Join(args, " ")}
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

func (a *app) requireLaunchd() (*schedule.Launchd, error) {
	if a.goos != "darwin" {
		line, err := a.cronLine()
		if err != nil {
			return nil, err
		}
		return nil, &cliError{
			err:  fmt.Errorf("spindle schedule uses launchd and only works on macOS (this is %s)", a.goos),
			fix:  "(crontab -l 2>/dev/null | " + a.cronFilter() + "; echo " + shellQuote(line) + ") | crontab -",
			note: "the fix adds an hourly cron job instead (replacing any earlier spindle line): " + line,
			code: exitUnsupported,
		}
	}
	return a.launchd()
}

// cronLine is the crontab entry equivalent to the launchd job. cron runs
// with a minimal PATH and environment, so the binary path is absolute and
// the XDG variables in effect are passed on; cron reads % as a newline.
func (a *app) cronLine() (string, error) {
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
	parts = append(parts, a.scheduledArgs()...)
	parts = append(parts, ">>", shellQuote(a.paths.LogFile()), "2>&1")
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

func (a *app) scheduleInstallCmd() *cobra.Command {
	var every time.Duration
	var program string
	cmd := &cobra.Command{
		Use:   "install",
		Short: "Install (or update) the launchd job that runs: spindle " + strings.Join(defaultScheduledArgs, " "),
		Long: `Installs a per-user LaunchAgent that runs "spindle ` + strings.Join(defaultScheduledArgs, " ") + `"
every hour and at login (so the first run starts right away). Warnings and
failures are appended to the sync log; check them with spindle schedule
status or spindle sync status. With --account <name> (other than default) it
installs that account's own job, which runs spindle tick --account <name>.`,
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
			env := map[string]string{}
			for _, k := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME"} {
				if v := os.Getenv(k); v != "" {
					env[k] = v
				}
			}
			if err := os.MkdirAll(a.paths.DataDir, 0o700); err != nil {
				return err
			}
			args := a.scheduledArgs()
			job := schedule.Job{Program: program, Args: args, Interval: every, LogPath: a.paths.LogFile(), Env: env}
			if err := l.Install(job); err != nil {
				return err
			}
			st := l.Status()
			if a.jsonOut {
				return a.writeJSON(map[string]any{"account": a.account.Name, "installed": true, "program": program, "args": args,
					"every": every.String(), "log": a.paths.LogFile(), "status": st})
			}
			a.printFields(
				"account", a.account.Name,
				"installed", l.PlistPath(),
				"runs", program+" "+strings.Join(args, " "),
				"every", every.String()+" and at login",
				"log", a.paths.LogFile(),
			)
			fmt.Fprintf(a.stdout, "\n%s check it with: %s\n", a.color.green("The first run has started;"), a.color.command(a.withAccount("spindle sync status")))
			return nil
		},
	}
	cmd.Flags().DurationVar(&every, "every", time.Hour, "how often to sync (at least 15m)")
	cmd.Flags().StringVar(&program, "program", "", "path of the spindle binary to run (default: this one)")
	return cmd
}

// checkUnattended makes sure a background sync can authenticate: the client
// ID must come from the config file (the job does not see the shell's
// environment) and a login token must exist.
func (a *app) checkUnattended() error {
	c, _, err := a.configFile()
	if err != nil {
		return err
	}
	// The default account's client_id serves accounts without their own.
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
		Short: "Stop and remove the launchd job",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if a.goos != "darwin" {
				return &cliError{
					err:  fmt.Errorf("spindle schedule uses launchd, which %s does not have, so there is no job to uninstall", a.goos),
					fix:  "crontab -l | " + a.cronFilter() + " | crontab -",
					note: "the fix removes a spindle cron line, if you added one",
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
		Short: "Show whether the launchd job is installed and how its last run went",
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
			l, err := a.launchd()
			if err != nil {
				return err
			}
			st := l.Status()
			if a.jsonOut {
				return a.writeJSON(map[string]any{"account": a.account.Name, "supported": true, "schedule": st, "log": a.paths.LogFile()})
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
			if st.LastExitCode != "" && st.LastExitCode != "0" && st.LastExitCode != "(never exited)" {
				fmt.Fprintf(a.stdout, "\n%s see the log above or run: %s\n", a.color.red("The last run failed;"), a.color.command(a.withAccount("spindle sync status")))
			}
			return nil
		},
	}
}
