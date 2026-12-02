package cli

import (
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/spf13/cobra"

	"github.com/michaelyang12/spindle/internal/config"
	"github.com/michaelyang12/spindle/internal/schedule"
	"github.com/michaelyang12/spindle/internal/spotify"
)

// scheduledArgs is what the scheduled job runs.
var scheduledArgs = []string{"sync", "--quiet", "--backup"}

func (a *app) scheduleCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "schedule",
		Short: "Run sync (and the daily backup) every hour in the background (macOS launchd)",
	}
	cmd.AddCommand(a.scheduleInstallCmd(), a.scheduleUninstallCmd(), a.scheduleStatusCmd())
	return cmd
}

func (a *app) requireLaunchd() (*schedule.Launchd, error) {
	if a.goos != "darwin" {
		return nil, &cliError{
			err:  fmt.Errorf("spindle schedule uses launchd and only works on macOS (this is %s)", a.goos),
			fix:  "crontab -e",
			note: "add a line such as: 0 * * * * spindle sync --quiet --backup",
		}
	}
	return a.launchd()
}

func (a *app) scheduleInstallCmd() *cobra.Command {
	var every time.Duration
	var program string
	cmd := &cobra.Command{
		Use:   "install",
		Short: "Install (or update) the launchd job that runs: spindle sync --quiet --backup",
		Long: `Installs a per-user LaunchAgent that runs "spindle sync --quiet --backup"
every hour and at login. Failures are appended to the sync log; check them
with spindle schedule status or spindle sync status.`,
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
			env := map[string]string{}
			for _, k := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME"} {
				if v := os.Getenv(k); v != "" {
					env[k] = v
				}
			}
			if err := os.MkdirAll(a.paths.DataDir, 0o700); err != nil {
				return err
			}
			job := schedule.Job{Program: program, Args: scheduledArgs, Interval: every, LogPath: a.paths.LogFile(), Env: env}
			if err := l.Install(job); err != nil {
				return err
			}
			st := l.Status()
			if a.jsonOut {
				return a.writeJSON(map[string]any{"installed": true, "program": program, "args": scheduledArgs,
					"every": every.String(), "log": a.paths.LogFile(), "status": st})
			}
			a.printFields(
				"installed", l.PlistPath(),
				"runs", program+" sync --quiet --backup",
				"every", every.String()+" and at login",
				"log", a.paths.LogFile(),
			)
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
	c, err := config.LoadFile(a.paths)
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
		Short: "Stop and remove the launchd job",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			l, err := a.requireLaunchd()
			if err != nil {
				return err
			}
			removed, err := l.Uninstall()
			if err != nil {
				return err
			}
			if a.jsonOut {
				return a.writeJSON(map[string]bool{"removed": removed})
			}
			if removed {
				fmt.Fprintln(a.stdout, "Removed the scheduled sync.")
			} else {
				fmt.Fprintln(a.stdout, "No scheduled sync was installed.")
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
			l, err := a.requireLaunchd()
			if err != nil {
				return err
			}
			st := l.Status()
			if a.jsonOut {
				return a.writeJSON(map[string]any{"schedule": st, "log": a.paths.LogFile()})
			}
			a.printFields(
				"schedule", st.Summary(),
				"plist", map[bool]string{true: st.Plist}[st.Installed],
				"program", st.Program,
				"state", st.State,
				"log", a.paths.LogFile(),
			)
			if st.LastExitCode != "" && st.LastExitCode != "0" && st.LastExitCode != "(never exited)" {
				fmt.Fprintf(a.stdout, "\nThe last run failed; see the log above or run: spindle sync status\n")
			}
			return nil
		},
	}
}
