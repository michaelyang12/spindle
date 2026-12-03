package schedule

import (
	"strconv"
	"strings"
)

// IntervalSeconds is how often the loaded job runs ("run interval = 3600
// seconds"); nil when launchd did not say.
func (s Status) IntervalSeconds() *int {
	return leadingInt(s.RunInterval)
}

// RunCount is how many times the job ran since it was loaded; nil when
// launchd did not say.
func (s Status) RunCount() *int {
	return leadingInt(s.Runs)
}

// LastExit is the exit code of the job's last finished run; nil when it
// never exited ("(never exited)") or launchd did not say.
func (s Status) LastExit() *int {
	return leadingInt(s.LastExitCode)
}

// leadingInt reads the integer that starts s ("78: Function not
// implemented" is 78).
func leadingInt(s string) *int {
	word, _, _ := strings.Cut(strings.TrimSpace(s), " ")
	n, err := strconv.Atoi(strings.TrimSuffix(word, ":"))
	if err != nil {
		return nil
	}
	return &n
}
