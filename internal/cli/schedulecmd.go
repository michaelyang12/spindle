package cli

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/michaelyang12/spindle/internal/config"
	"github.com/michaelyang12/spindle/internal/contract"
	"github.com/michaelyang12/spindle/internal/schedule"
	"github.com/michaelyang12/spindle/internal/spotify"
)

func (a *app) scheduleCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "schedule",
		Short: "Run sync (and the daily backup) every hour in the background (macOS launchd)",
	}
	cmd.AddCommand(a.scheduleInstallCmd(), a.scheduleUninstallCmd(), a.scheduleStatusCmd())
	return cmd
}

// launchdOnly fails schedule install and uninstall where spindle does not
// manage the job, offering the crontab edit that does what was asked. A
// program that cannot be scheduled is reported first.
func (a *app) launchdOnly(install bool, program string) error {
	mech := a.mechanism()
	if mech != nil && *mech == contract.MechanismLaunchd {
		return nil
	}
	job, problem, err := a.plannedJob(program, defaultEvery)
	if err != nil {
		return err
	}
	if install && problem != "" {
		return programError(job, problem)
	}
	var line *string
	if mech != nil && problem == "" {
		l := a.cronLine(job)
		line = &l
	}
	if install {
		msg := fmt.Sprintf("spindle schedule uses launchd and only works on macOS (this is %s)", a.goos)
		if line == nil {
			return a.unsupportedSchedule(msg, nil)
		}
		return a.unsupportedSchedule(msg, line, cronAddAction(*line))
	}
	msg := fmt.Sprintf("spindle schedule uses launchd, which %s does not have, so there is no job to uninstall", a.goos)
	if mech == nil {
		return a.unsupportedSchedule(msg, line)
	}
	return a.unsupportedSchedule(msg, line, cronRemoveAction())
}

func (a *app) scheduleInstallCmd() *cobra.Command {
	var every time.Duration
	var program string
	cmd := &cobra.Command{
		Use:   "install",
		Short: "Install (or update) the launchd job that runs: spindle " + strings.Join(scheduledArgs, " "),
		Long: `Installs a per-user LaunchAgent that runs "spindle ` + strings.Join(scheduledArgs, " ") + `"
every hour and at login (so the first run starts right away). A run that
overlaps another sync or a plan apply exits at once. Warnings and failures
are appended to the sync log; check them with spindle schedule status or
spindle sync status. Elsewhere spindle does not manage the job: the error
carries the crontab command that adds it.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := a.launchdOnly(true, program); err != nil {
				return err
			}
			l, err := a.launchd()
			if err != nil {
				return err
			}
			if every < 15*time.Minute {
				return usageError(cmd, errors.New("--every must be at least 15m"))
			}
			if err := a.checkUnattended(); err != nil {
				return err
			}
			job, problem, err := a.plannedJob(program, every)
			if err != nil {
				return err
			}
			if problem != "" {
				return programError(job, problem)
			}
			if err := os.MkdirAll(a.paths.DataDir, 0o700); err != nil {
				return err
			}
			env := map[string]string{}
			for _, v := range job.Env {
				env[v.Name] = v.Value
			}
			if err := l.Install(schedule.Job{Program: job.Program, Args: job.Argv[1:], Interval: every, LogPath: a.paths.LogFile(), Env: env}); err != nil {
				return err
			}
			change := "installed"
			doc, err := a.scheduleState(job, "", &change)
			if err != nil {
				return err
			}
			if a.jsonOut {
				return a.writeDoc("schedule", doc, nil)
			}
			a.printFields(
				"installed", *doc.DefinitionPath,
				"runs", strings.Join(job.Argv, " "),
				"every", every.String()+" and at login",
				"log", doc.LogPath,
			)
			fmt.Fprintf(a.stdout, "\n%s check it with: %s\n", a.color.green("The first run has started;"), a.color.command("spindle sync status"))
			return nil
		},
	}
	cmd.Flags().DurationVar(&every, "every", defaultEvery, "how often to sync (at least 15m)")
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
		if os.Getenv("SPINDLE_CLIENT_ID") == "" {
			return spotify.ErrNoClientID
		}
		return relabel(spotify.ErrNoClientID.Error()+": SPINDLE_CLIENT_ID is set in this shell, but the scheduled job does not inherit it", spotify.ErrNoClientID)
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
			if err := a.launchdOnly(false, ""); err != nil {
				return err
			}
			l, err := a.launchd()
			if err != nil {
				return err
			}
			removed, err := l.Uninstall()
			if err != nil {
				return err
			}
			change := "unchanged"
			if removed {
				change = "removed"
			}
			job, problem, err := a.plannedJob("", defaultEvery)
			if err != nil {
				return err
			}
			doc, err := a.scheduleState(job, problem, &change)
			if err != nil {
				return err
			}
			if a.jsonOut {
				return a.writeDoc("schedule", doc, nil)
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
		Short: "Show whether the background sync job is installed and how its last run went",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			job, problem, err := a.plannedJob("", defaultEvery)
			if err != nil {
				return err
			}
			doc, err := a.scheduleState(job, problem, nil)
			if err != nil {
				return err
			}
			if a.jsonOut {
				return a.writeDoc("schedule", doc, nil)
			}
			a.printSchedule(doc)
			return nil
		},
	}
}

// printSchedule renders schedule status for a person.
func (a *app) printSchedule(doc scheduleDoc) {
	problem := ""
	if doc.ProgramProblem != nil {
		problem = a.color.red(strings.ReplaceAll(*doc.ProgramProblem, "_", " ") + ": " + doc.Job.Program)
	}
	if doc.Mechanism == nil || *doc.Mechanism != contract.MechanismLaunchd {
		line := ""
		if doc.CrontabLine != nil {
			line = *doc.CrontabLine
		}
		a.printFields(
			"schedule", "not managed by spindle on "+doc.Platform+" (launchd is macOS only)",
			"cron line", line,
			"program", problem,
			"log", doc.LogPath,
		)
		return
	}
	plist, state := "", ""
	if *doc.Installed {
		plist = *doc.DefinitionPath
	}
	if doc.LastRun != nil && doc.LastRun.State != nil {
		state = *doc.LastRun.State
	}
	a.printFields(
		"schedule", scheduleSummaryText(doc.ScheduleSummary),
		"plist", plist,
		"program", problem,
		"state", state,
		"log", doc.LogPath,
	)
	if doc.LastRun != nil && doc.LastRun.LastExitCode != nil && *doc.LastRun.LastExitCode != 0 {
		fmt.Fprintf(a.stdout, "\n%s see the log above or run: %s\n", a.color.red("The last run failed;"), a.color.command("spindle sync status"))
	}
}

// scheduleSummaryText describes the launchd job in one line.
func scheduleSummaryText(s contract.ScheduleSummary) string {
	switch {
	case !*s.Installed && !*s.Loaded:
		return "not installed (spindle schedule install)"
	case !*s.Loaded:
		return "installed but not loaded (spindle schedule install to reload)"
	}
	parts := []string{"installed"}
	if s.IntervalSeconds != nil {
		parts = append(parts, "every "+(time.Duration(*s.IntervalSeconds)*time.Second).String())
	}
	if r := s.LastRun; r != nil && r.RunCount != nil {
		parts = append(parts, plural(*r.RunCount, "run", "runs"))
	}
	if r := s.LastRun; r != nil && r.LastExitCode != nil {
		parts = append(parts, "last exit code "+strconv.Itoa(*r.LastExitCode))
	}
	return strings.Join(parts, ", ")
}
