package schedule

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Label identifies the default account's launchd job.
const Label = "com.github.michaelyang12.spindle.sync"

// LabelFor names the launchd job of an account: Label for the default
// account (so jobs installed before accounts are still found), else Label
// with the account name appended.
func LabelFor(account string) string {
	if account == "" || account == "default" {
		return Label
	}
	return Label + "." + account
}

type Job struct {
	// Label defaults to Label.
	Label    string
	Program  string
	Args     []string
	Interval time.Duration
	LogPath  string
	Env      map[string]string
}

// Launchd installs Job as a per-user LaunchAgent.
type Launchd struct {
	Home string
	UID  int
	// Label is the job's launchd label; empty means Label.
	Label string
	// Run executes launchctl; replaceable in tests.
	Run   func(args ...string) ([]byte, error)
	Sleep func(time.Duration)
}

func NewLaunchd() (*Launchd, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	return &Launchd{Home: home, UID: os.Getuid(), Sleep: time.Sleep, Run: func(args ...string) ([]byte, error) {
		return exec.Command("launchctl", args...).CombinedOutput()
	}}, nil
}

// ResolveProgram picks the path the job should run. A Homebrew install runs
// from a versioned Cellar (formula) or Caskroom (cask) directory that
// upgrades delete, so the stable <prefix>/bin/spindle link is used instead
// when it exists.
func ResolveProgram(exe string) string {
	for _, dir := range []string{"/Cellar/spindle/", "/Caskroom/spindle/"} {
		if i := strings.Index(exe, dir); i > 0 {
			link := exe[:i] + "/bin/spindle"
			if _, err := os.Stat(link); err == nil {
				return link
			}
		}
	}
	return exe
}

func (l *Launchd) label() string {
	if l.Label == "" {
		return Label
	}
	return l.Label
}

func (l *Launchd) PlistPath() string {
	return filepath.Join(l.Home, "Library", "LaunchAgents", l.label()+".plist")
}

func (l *Launchd) domain() string { return fmt.Sprintf("gui/%d", l.UID) }

func xmlEscape(s string) string {
	var b bytes.Buffer
	xml.EscapeText(&b, []byte(s))
	return b.String()
}

// Plist renders the LaunchAgent property list for j.
func Plist(j Job) []byte {
	label := j.Label
	if label == "" {
		label = Label
	}
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>` + xmlEscape(label) + `</string>
	<key>ProgramArguments</key>
	<array>
`)
	for _, a := range append([]string{j.Program}, j.Args...) {
		b.WriteString("\t\t<string>" + xmlEscape(a) + "</string>\n")
	}
	b.WriteString("\t</array>\n")
	fmt.Fprintf(&b, "\t<key>StartInterval</key>\n\t<integer>%d</integer>\n", int(j.Interval.Seconds()))
	b.WriteString("\t<key>RunAtLoad</key>\n\t<true/>\n")
	b.WriteString("\t<key>ProcessType</key>\n\t<string>Background</string>\n")
	if j.LogPath != "" {
		b.WriteString("\t<key>StandardOutPath</key>\n\t<string>" + xmlEscape(j.LogPath) + "</string>\n")
		b.WriteString("\t<key>StandardErrorPath</key>\n\t<string>" + xmlEscape(j.LogPath) + "</string>\n")
	}
	if len(j.Env) > 0 {
		keys := make([]string, 0, len(j.Env))
		for k := range j.Env {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		b.WriteString("\t<key>EnvironmentVariables</key>\n\t<dict>\n")
		for _, k := range keys {
			b.WriteString("\t\t<key>" + xmlEscape(k) + "</key>\n\t\t<string>" + xmlEscape(j.Env[k]) + "</string>\n")
		}
		b.WriteString("\t</dict>\n")
	}
	b.WriteString("</dict>\n</plist>\n")
	return []byte(b.String())
}

// Install writes the plist and (re)loads it.
func (l *Launchd) Install(j Job) error {
	if err := os.MkdirAll(filepath.Dir(l.PlistPath()), 0o755); err != nil {
		return err
	}
	j.Label = l.label()
	if err := os.WriteFile(l.PlistPath(), Plist(j), 0o644); err != nil {
		return err
	}
	l.Run("bootout", l.domain()+"/"+l.label())
	// bootout returns before the old job is fully gone (a running sync may
	// take seconds to exit), and bootstrapping meanwhile fails with an I/O
	// error, so retry for up to about 10 seconds.
	var out []byte
	var err error
	for attempt := 0; attempt < 20; attempt++ {
		if out, err = l.Run("bootstrap", l.domain(), l.PlistPath()); err == nil {
			return nil
		}
		l.Sleep(500 * time.Millisecond)
	}
	return fmt.Errorf("launchctl bootstrap %s %s: %v: %s", l.domain(), l.PlistPath(), err, strings.TrimSpace(string(out)))
}

// Uninstall unloads the job and deletes the plist. It reports whether
// anything was installed.
func (l *Launchd) Uninstall() (bool, error) {
	_, statErr := os.Stat(l.PlistPath())
	l.Run("bootout", l.domain()+"/"+l.label())
	err := os.Remove(l.PlistPath())
	if errors.Is(err, fs.ErrNotExist) {
		return statErr == nil, nil
	}
	return err == nil, err
}

type Status struct {
	Installed    bool   `json:"installed"`
	Loaded       bool   `json:"loaded"`
	Plist        string `json:"plist"`
	State        string `json:"state,omitempty"`
	Runs         string `json:"runs,omitempty"`
	LastExitCode string `json:"last_exit_code,omitempty"`
	RunInterval  string `json:"run_interval,omitempty"`
	Program      string `json:"program,omitempty"`
}

func (l *Launchd) Status() Status {
	st := Status{Plist: l.PlistPath()}
	if _, err := os.Stat(l.PlistPath()); err == nil {
		st.Installed = true
	}
	out, err := l.Run("print", l.domain()+"/"+l.label())
	if err != nil {
		return st
	}
	st.Loaded = true
	fields := map[string]*string{"state": &st.State, "runs": &st.Runs, "last exit code": &st.LastExitCode,
		"run interval": &st.RunInterval, "program": &st.Program}
	for _, line := range strings.Split(string(out), "\n") {
		key, val, ok := strings.Cut(strings.TrimSpace(line), " = ")
		// Nested sections repeat some keys; the job's own come first.
		if dst := fields[key]; ok && dst != nil && *dst == "" {
			*dst = val
		}
	}
	return st
}

// Summary describes the job in one line.
func (s Status) Summary() string {
	switch {
	case !s.Installed && !s.Loaded:
		return "not installed (spindle schedule install)"
	case !s.Loaded:
		return "installed but not loaded (spindle schedule install to reload)"
	}
	parts := []string{"installed"}
	if s.RunInterval != "" {
		parts = append(parts, "every "+s.RunInterval)
	}
	if s.Runs != "" {
		parts = append(parts, s.Runs+" runs")
	}
	if s.LastExitCode != "" {
		parts = append(parts, "last exit code "+s.LastExitCode)
	}
	return strings.Join(parts, ", ")
}
