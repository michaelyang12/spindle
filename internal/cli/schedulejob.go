package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/michaelyang12/spindle/internal/contract"
	"github.com/michaelyang12/spindle/internal/schedule"
)

// scheduledArgs is what the scheduled job runs. --skip-if-locked makes a
// run that overlaps another sync or a plan apply exit 0.
var scheduledArgs = []string{"sync", "--quiet", "--backup", "--skip-if-locked"}

// cronMarker identifies spindle's line in a crontab. It is a prefix of the
// arguments, so it also matches lines written before --skip-if-locked.
var cronMarker = " sync --quiet --backup"

// defaultEvery is the job's interval unless install is given --every; cron
// lines are always hourly.
const defaultEvery = time.Hour

// scheduleDoc is urn:spindle:schedule:2 data.
type scheduleDoc struct {
	contract.ScheduleSummary
	Change          *string           `json:"change"`
	Job             scheduleJob       `json:"job"`
	ProgramProblem  *string           `json:"program_problem"`
	DefinitionPath  *string           `json:"definition_path"`
	CrontabLine     *string           `json:"crontab_line"`
	ExternalActions []contract.Action `json:"external_actions"`
}

// scheduleJob is the job spindle installs, or would install.
type scheduleJob struct {
	Program         string   `json:"program"`
	Argv            []string `json:"argv"`
	Env             []envVar `json:"env"`
	IntervalSeconds int      `json:"interval_seconds"`
}

type envVar struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// Program problems: why a program cannot be scheduled.
const (
	programNotFound      = "not_found"
	programNotExecutable = "not_executable"
	programTemporary     = "temporary_build"
)

// plannedJob is the job for program (this binary when ""), running every
// interval, with the XDG directories in effect, which a scheduler does not
// inherit. problem says why program cannot be scheduled, or is "".
func (a *app) plannedJob(program string, every time.Duration) (scheduleJob, string, error) {
	if program == "" {
		exe, err := a.executable()
		if err != nil {
			return scheduleJob{}, "", err
		}
		program = schedule.ResolveProgram(exe)
	}
	abs, err := filepath.Abs(program)
	if err != nil {
		return scheduleJob{}, "", err
	}
	job := scheduleJob{Program: abs, Argv: append([]string{abs}, scheduledArgs...), Env: []envVar{},
		IntervalSeconds: int(every.Seconds())}
	for _, k := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME"} {
		if v := os.Getenv(k); v != "" {
			job.Env = append(job.Env, envVar{Name: k, Value: v})
		}
	}
	return job, programProblem(abs), nil
}

// programProblem checks that a scheduler can start the program at abs: an
// executable file that is not a temporary build (go run deletes its
// binary).
func programProblem(abs string) string {
	fi, err := os.Stat(abs)
	switch {
	case err != nil:
		return programNotFound
	case fi.IsDir() || fi.Mode().Perm()&0o111 == 0:
		return programNotExecutable
	case strings.Contains(abs, string(filepath.Separator)+"go-build"):
		return programTemporary
	}
	return ""
}

// programError is the error install reports for a program problem.
func programError(job scheduleJob, problem string) error {
	fix := "spindle schedule install --program <path of an installed spindle binary>"
	var err error
	note := ""
	switch problem {
	case programNotFound:
		err = fmt.Errorf("program %s: no such file", job.Program)
	case programNotExecutable:
		err = fmt.Errorf("program %s is not an executable file", job.Program)
	default:
		err = fmt.Errorf("program %s is a temporary build that will be deleted", job.Program)
		note = "install spindle first (go install, or brew install), or pass the path of a built binary"
	}
	return &cliError{err: err, fix: fix, note: note, code: contract.Usage}
}

// mechanism names how jobs are scheduled on this platform: launchd, which
// spindle manages; cron, which the person edits; or none known.
func (a *app) mechanism() *string {
	var m string
	switch a.goos {
	case "darwin":
		m = contract.MechanismLaunchd
	case "windows", "plan9":
		return nil
	default:
		m = contract.MechanismCron
	}
	return &m
}

// scheduleState reports the job: what launchd says about it, or the
// crontab line and the commands that add and remove it.
func (a *app) scheduleState(job scheduleJob, problem string, change *string) (scheduleDoc, error) {
	mech := a.mechanism()
	doc := scheduleDoc{ScheduleSummary: contract.ScheduleSummary{Platform: a.goos, Mechanism: mech, LogPath: a.paths.LogFile()},
		Change: change, Job: job, ExternalActions: []contract.Action{}}
	if problem != "" {
		doc.ProgramProblem = &problem
	}
	if mech != nil && *mech == contract.MechanismLaunchd {
		l, err := a.launchd()
		if err != nil {
			return scheduleDoc{}, err
		}
		st := l.Status()
		plist := l.PlistPath()
		doc.Supported, doc.Installed, doc.Loaded, doc.DefinitionPath = true, &st.Installed, &st.Loaded, &plist
		if st.Loaded {
			doc.IntervalSeconds = st.IntervalSeconds()
			var state *string
			if st.State != "" {
				state = &st.State
			}
			doc.LastRun = &contract.LastRun{State: state, RunCount: st.RunCount(), LastExitCode: st.LastExit()}
		}
		return doc, nil
	}
	if mech != nil && problem == "" {
		line := a.cronLine(job)
		doc.CrontabLine = &line
		doc.ExternalActions = []contract.Action{cronAddAction(line), cronRemoveAction()}
	}
	return doc, nil
}

// cronLine is the crontab entry equivalent to the job. cron runs with a
// minimal PATH and environment, so the program path is absolute and the
// XDG variables in effect are passed on; cron reads % as a newline.
func (a *app) cronLine(job scheduleJob) string {
	parts := []string{"0 * * * *"}
	for _, v := range job.Env {
		parts = append(parts, v.Name+"="+shellQuote(v.Value))
	}
	parts = append(parts, shellQuote(job.Program))
	parts = append(parts, job.Argv[1:]...)
	parts = append(parts, ">>", shellQuote(a.paths.LogFile()), "2>&1")
	return strings.ReplaceAll(strings.Join(parts, " "), "%", `\%`)
}

func cronAddAction(line string) contract.Action {
	return externalAction("add an hourly cron job that runs spindle sync (replacing any earlier spindle line)",
		"(crontab -l 2>/dev/null | grep -vF "+shellQuote(cronMarker)+"; echo "+shellQuote(line)+") | crontab -", "")
}

func cronRemoveAction() contract.Action {
	return externalAction("remove spindle's cron job", "crontab -l | grep -vF "+shellQuote(cronMarker)+" | crontab -", "")
}

// unsupportedSchedule is the error schedule install and uninstall report
// where spindle does not manage the job; actions are the crontab edits
// that do what was asked.
func (a *app) unsupportedSchedule(msg string, line *string, actions ...contract.Action) error {
	var entry any
	if line != nil {
		entry = *line
	}
	return &cliError{err: errors.New(msg), code: contract.UnsupportedPlatform, actions: actions,
		details: map[string]any{"platform": a.goos, "expected_entry": entry}}
}
