package contract

import (
	"slices"

	"github.com/michaelyang12/spindle/schemas"
)

// Manifest is the data of spindle contract: the machine-readable form of
// docs/contract/commands.md and guarantees.md.
type Manifest struct {
	Contract        string          `json:"contract"`
	Invocation      Invocation      `json:"invocation"`
	Commands        []Command       `json:"commands"`
	Schemas         []SchemaEntry   `json:"schemas"`
	ErrorCodes      []ErrorCodeInfo `json:"error_codes"`
	ExitCodes       []ExitCodeInfo  `json:"exit_codes"`
	QuotaModel      QuotaModel      `json:"quota_model"`
	SyncPolicy      SyncPolicy      `json:"sync_policy"`
	RetryDefaults   RetryDefaults   `json:"retry_defaults"`
	MatchKeyVersion int             `json:"match_key_version"`
	InputFormats    []InputFormat   `json:"input_formats"`
	Env             []EnvVar        `json:"env"`
}

// Command is one command in the manifest.
type Command struct {
	Path          []string `json:"path"`
	Summary       string   `json:"summary"`
	Args          []Arg    `json:"args"`
	Flags         []Flag   `json:"flags"`
	Effects       Effects  `json:"effects"`
	InputSchemas  []string `json:"input_schemas"`
	OutputSchemas []string `json:"output_schemas"`
	JSONExempt    bool     `json:"json_exempt"`
	ErrorCodes    []Code   `json:"error_codes"`
}

// Flag is one flag a command accepts.
type Flag struct {
	Name                 string   `json:"name"`
	Shorthand            *string  `json:"shorthand"`
	ValueType            string   `json:"value_type"`
	Choices              []string `json:"choices"`
	Default              any      `json:"default"`
	Override             bool     `json:"override"`
	RequiresConfirmation bool     `json:"requires_confirmation"`
	Description          string   `json:"description"`
}

// Overrides are flags that skip a safety check; an agent needs the
// person's OK to pass them.
var Overrides = []string{"--force", "--overwrite", "--resend-create"}

// Invocation is the invocation grammar (docs/contract/README.md).
type Invocation struct {
	Synopsis         string   `json:"synopsis"`
	CommandPathFirst bool     `json:"command_path_first"`
	EndOfFlags       string   `json:"end_of_flags"`
	Stdin            string   `json:"stdin"`
	BoolTrueValues   []string `json:"bool_true_values"`
	BoolFalseValues  []string `json:"bool_false_values"`
	JSONFlag         string   `json:"json_flag"`
	Paging           Paging   `json:"paging"`
}

// Paging names the paging flags.
type Paging struct {
	LimitFlag  string `json:"limit_flag"`
	OffsetFlag string `json:"offset_flag"`
	NoCap      int    `json:"no_cap"`
}

// TheInvocation is spindle's invocation grammar.
var TheInvocation = Invocation{
	Synopsis:         "spindle <command path> [arguments and flags in any order] [-- arguments]",
	CommandPathFirst: true,
	EndOfFlags:       "--",
	Stdin:            "-",
	BoolTrueValues:   []string{"1", "t", "T", "TRUE", "true", "True"},
	BoolFalseValues:  []string{"0", "f", "F", "FALSE", "false", "False"},
	JSONFlag:         "--json",
	Paging:           Paging{LimitFlag: "--limit", OffsetFlag: "--offset", NoCap: 0},
}

// SchemaEntry lists one embedded schema.
type SchemaEntry struct {
	Name string `json:"name"`
	URN  string `json:"urn"`
	Kind string `json:"kind"`
}

// SchemaEntries lists every embedded schema, ordered by URN.
func SchemaEntries() []SchemaEntry {
	var out []SchemaEntry
	for _, s := range schemas.All() {
		out = append(out, SchemaEntry{Name: s.Name, URN: s.URN, Kind: string(s.Kind)})
	}
	return out
}

// ErrorCodeInfo is one row of the error-code table.
type ErrorCodeInfo struct {
	Code     Code   `json:"code"`
	ExitCode int    `json:"exit_code"`
	Class    string `json:"class"`
}

// ExitCodeInfo is one row of the exit-code table.
type ExitCodeInfo struct {
	ExitClass
	Codes []Code `json:"codes"`
}

// ErrorCodeTable lists every code with its exit code, ordered by code.
func ErrorCodeTable() []ErrorCodeInfo {
	var out []ErrorCodeInfo
	for _, c := range Codes() {
		out = append(out, ErrorCodeInfo{Code: c, ExitCode: c.ExitCode(), Class: c.Class()})
	}
	return out
}

// ExitCodeTable lists every exit code with its codes.
func ExitCodeTable() []ExitCodeInfo {
	var out []ExitCodeInfo
	for _, x := range ExitClasses {
		codes := CodesWithExit(x.ExitCode)
		if codes == nil {
			codes = []Code{}
		}
		out = append(out, ExitCodeInfo{ExitClass: x, Codes: codes})
	}
	return out
}

// QuotaModel is spindle's declared model of Spotify's quota (G3).
type QuotaModel struct {
	Version         int           `json:"version"`
	Window          string        `json:"window"`
	WindowPromised  bool          `json:"window_promised"`
	RemainingKnown  bool          `json:"remaining_known"`
	RequestsCounted string        `json:"requests_counted"`
	Buckets         []QuotaBucket `json:"buckets"`
}

// QuotaBucket is one bucket of the quota model.
type QuotaBucket struct {
	Bucket     string   `json:"bucket"`
	Endpoints  []string `json:"endpoints"`
	QuotaScope string   `json:"quota_scope"`
}

// TheQuotaModel is quota model version 1.
var TheQuotaModel = QuotaModel{
	Version: 1, Window: "rolling_24h", RequestsCounted: "every_attempt",
	Buckets: []QuotaBucket{
		{"playlists", []string{"/me/playlists", "/playlists/..."}, "bucket"},
		{"library", []string{"/me/tracks", "/me/albums", "/me/following", "/me/library"}, "bucket"},
		{"plays", []string{"/me/player/..."}, "bucket"},
		{"top", []string{"/me/top/..."}, "bucket"},
		{"catalog", []string{"/artists", "/tracks", "/albums", "/search"}, "bucket"},
		{"account", []string{"/me"}, "all"},
	},
}

// SyncPolicy says when a plain sync re-reads each step (G5).
type SyncPolicy struct {
	Steps               []SyncPolicyStep `json:"steps"`
	ArtistLookupsPerRun int              `json:"artist_lookups_per_run"`
}

// SyncPolicyStep is one step of the sync policy.
type SyncPolicyStep struct {
	Step               string   `json:"step"`
	MinIntervalSeconds int      `json:"min_interval_seconds"`
	ReadsKinds         []string `json:"reads_kinds"`
	Buckets            []string `json:"buckets"`
}

// StepKinds and StepBuckets describe what each sync step reads and spends.
var (
	StepKinds = map[string][]string{
		"plays":     {"plays"},
		"library":   {"saved_tracks", "saved_albums", "followed_artists"},
		"playlists": {"playlists"},
		"top":       {"top"},
	}
	StepBuckets = map[string][]string{
		"plays":     {"plays", "catalog"},
		"library":   {"library", "catalog"},
		"playlists": {"playlists", "catalog", "account"},
		"top":       {"top", "catalog"},
	}
)

// RetryDefaults are the waits spindle uses when Spotify or a lock gives no
// time (errors.md#retry).
type RetryDefaults struct {
	RateLimitSeconds        int `json:"rate_limit_seconds"`
	QuotaSeconds            int `json:"quota_seconds"`
	PollSeconds             int `json:"poll_seconds"`
	SyncLockWaitMS          int `json:"sync_lock_wait_ms"`
	TokenLockWaitMS         int `json:"token_lock_wait_ms"`
	BusyTimeoutMS           int `json:"busy_timeout_ms"`
	MaxInProcessWaitSeconds int `json:"max_in_process_wait_seconds"`
}

// InputFormat is one input format and the majors spindle reads.
type InputFormat struct {
	Name           string   `json:"name"`
	URN            string   `json:"urn"`
	Major          int      `json:"major"`
	AcceptedMajors []int    `json:"accepted_majors"`
	ReadBy         []string `json:"read_by"`
}

// InputFormats lists every input format, ordered by name; ReadBy comes from
// the command table.
func InputFormats() []InputFormat {
	var out []InputFormat
	for _, s := range schemas.All() {
		if s.Kind != schemas.Input {
			continue
		}
		var readBy []string
		for _, c := range Commands {
			if slices.Contains(c.InputSchemas, s.URN) {
				readBy = append(readBy, c.Path)
			}
		}
		slices.Sort(readBy)
		out = append(out, InputFormat{Name: s.Name, URN: s.URN, Major: s.Major, AcceptedMajors: []int{s.Major}, ReadBy: readBy})
	}
	slices.SortFunc(out, func(a, b InputFormat) int {
		if a.Name < b.Name {
			return -1
		}
		if a.Name > b.Name {
			return 1
		}
		return 0
	})
	return out
}

// EnvVar is an environment variable spindle reads.
type EnvVar struct {
	Name        string   `json:"name"`
	Affects     []string `json:"affects"`
	Description string   `json:"description"`
}

// TheEnv lists every environment variable spindle reads, ordered by name.
var TheEnv = []EnvVar{
	{"CLICOLOR_FORCE", []string{"text_color"}, "Any value but 0 forces colour in text output."},
	{"NO_COLOR", []string{"text_color"}, "Any value turns colour off in text output."},
	{"SPINDLE_CLIENT_ID", []string{"client_id"}, "Overrides the client_id config key."},
	{"SPINDLE_REDIRECT_PORT", []string{"redirect_port"}, "Overrides the redirect_port config key."},
	{"TERM", []string{"text_color"}, "dumb turns colour off in text output."},
	{"XDG_CONFIG_HOME", []string{"config_file", "token_file"}, "Base directory of the config and token files."},
	{"XDG_DATA_HOME", []string{"database", "backups_dir", "sync_log"}, "Base directory of the database, backups and sync log."},
}
