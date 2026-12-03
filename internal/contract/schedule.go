package contract

// ScheduleSummary is the background sync job's state (common.v2.json
// ScheduleSummaryOpen), as schedule status and sync status report it. It
// has one shape on every platform, with null for what spindle cannot know.
type ScheduleSummary struct {
	Platform        string   `json:"platform"`
	Mechanism       *string  `json:"mechanism"`
	Supported       bool     `json:"supported"`
	Installed       *bool    `json:"installed"`
	Loaded          *bool    `json:"loaded"`
	IntervalSeconds *int     `json:"interval_seconds"`
	LastRun         *LastRun `json:"last_run"`
	LogPath         string   `json:"log_path"`
}

// LastRun is what the scheduler reports about the job's runs.
type LastRun struct {
	State        *string `json:"state"`
	RunCount     *int    `json:"run_count"`
	LastExitCode *int    `json:"last_exit_code"`
}

// Schedule mechanisms.
const (
	MechanismLaunchd = "launchd"
	MechanismCron    = "cron"
)
