package contract

import (
	"slices"
	"time"
)

// SyncSteps lists the sync steps in the order they run.
var SyncSteps = []string{"plays", "library", "playlists", "top"}

// DataKinds lists every data kind (G1), in schema order.
var DataKinds = []string{"plays", "saved_tracks", "saved_albums", "followed_artists", "playlists", "top", "artist_details"}

// Minimum intervals of the sync policy (G5): a plain sync re-reads a step
// only once its interval has passed since the step last read its data.
const (
	PlaysEvery     = 0
	LibraryEvery   = 12 * time.Hour
	PlaylistsEvery = 12 * time.Hour
	TopEvery       = 20 * time.Hour
)

// StepMinInterval is each step's minimum interval.
var StepMinInterval = map[string]time.Duration{
	"plays": PlaysEvery, "library": LibraryEvery, "playlists": PlaylistsEvery, "top": TopEvery,
}

// KindStep is the sync step that reads each data kind; artist_details is
// read by every step (artist lookups) and has none.
func KindStep(kind string) string {
	for _, s := range SyncSteps {
		if slices.Contains(StepKinds[s], kind) {
			return s
		}
	}
	return ""
}

// Sync outcomes (G5).
const (
	OutcomeComplete = "complete"
	OutcomePartial  = "partial"
	OutcomeNone     = "none"
)

// Step statuses and skip reasons (G5).
const (
	StepOK      = "ok"
	StepError   = "error"
	StepSkipped = "skipped"

	SkipNotDue                = "not_due"
	SkipBackedOff             = "backed_off"
	SkipBucketExhausted       = "bucket_exhausted_this_run"
	SkipStoppedAfterRateLimit = "stopped_after_rate_limit"
	SkipStoppedAfterError     = "stopped_after_error"
)

// SyncStepResult is one requested sync step.
type SyncStepResult struct {
	Step       string         `json:"step"`
	Status     string         `json:"status"`
	Skip       *StepSkip      `json:"skip"`
	Error      *EmbeddedError `json:"error"`
	Counts     any            `json:"counts"`
	Requests   *RequestCounts `json:"requests"`
	DurationMS *int64         `json:"duration_ms"`
	FinishedAt *string        `json:"finished_at"`
}

// StepSkip says why a step did not run. Code is what the skip counts as
// when the run's exit code is chosen; nil for not_due.
type StepSkip struct {
	Reason    string   `json:"reason"`
	Code      *Code    `json:"code"`
	DueAt     *string  `json:"due_at"`
	Backoff   *Backoff `json:"backoff"`
	StoppedBy *string  `json:"stopped_by"`
}

// EmbeddedError is why a step failed: what an error document would carry.
type EmbeddedError struct {
	Code     Code   `json:"code"`
	ExitCode int    `json:"exit_code"`
	Message  string `json:"message"`
	Retry    *Retry `json:"retry"`
}

// Embed reduces an error object to an EmbeddedError.
func (e Error) Embed() EmbeddedError {
	return EmbeddedError{Code: e.Code, ExitCode: e.ExitCode, Message: e.Message, Retry: e.Retry}
}

// Backoff is a recorded request from Spotify not to call it (G4).
type Backoff struct {
	Scope             string        `json:"scope"`
	Bucket            *string       `json:"bucket"`
	Cause             *string       `json:"cause"`
	Until             string        `json:"until"`
	RecordedAt        *string       `json:"recorded_at"`
	RetryAfterSeconds *int          `json:"retry_after_seconds"`
	Source            string        `json:"source"`
	Blocks            BackoffBlocks `json:"blocks"`
}

// BackoffBlocks names the sync steps and commands a back-off holds.
type BackoffBlocks struct {
	Steps    []string `json:"steps"`
	Commands []string `json:"commands"`
}

// BlockedSteps lists the sync steps whose own bucket a back-off holds:
// every step for scope all (bucket ""), else those that read from bucket.
// A catalog back-off holds artist lookups, not a step.
func BlockedSteps(bucket string) []string {
	out := []string{}
	for _, s := range SyncSteps {
		if bucket == "" || StepBuckets[s][0] == bucket {
			out = append(out, s)
		}
	}
	return out
}

// BlockedCommands lists, sorted, the commands gated by back-offs that may
// spend bucket (every one for scope all, bucket "").
func BlockedCommands(bucket string) []string {
	out := []string{}
	for _, c := range Commands {
		if !c.Effects.Spotify.GatedByBackoffs {
			continue
		}
		if bucket == "" || slices.ContainsFunc(c.Effects.Spotify.Buckets, func(b BucketUse) bool { return b.Bucket == bucket }) {
			out = append(out, c.Path)
		}
	}
	slices.Sort(out)
	return out
}

// LockHolder is the process holding a lock, as its lock file records it.
type LockHolder struct {
	Command   string   `json:"command"`
	Argv      []string `json:"argv"`
	PID       int      `json:"pid"`
	StartedAt string   `json:"started_at"`
}

// Typed counts of each sync step. A count the step did not reach is nil.
type (
	PlaysCounts struct {
		StoredCount *int `json:"stored_count"`
		AddedCount  *int `json:"added_count"`
	}
	SavedCounts struct {
		TotalCount   *int `json:"total_count"`
		AddedCount   *int `json:"added_count"`
		RemovedCount *int `json:"removed_count"`
	}
	FollowedCounts struct {
		TotalCount   *int `json:"total_count"`
		RemovedCount *int `json:"removed_count"`
	}
	LibraryCounts struct {
		SavedTracks     SavedCounts    `json:"saved_tracks"`
		SavedAlbums     SavedCounts    `json:"saved_albums"`
		FollowedArtists FollowedCounts `json:"followed_artists"`
	}
	PlaylistsCounts struct {
		TotalCount   *int `json:"total_count"`
		UpdatedCount *int `json:"updated_count"`
		RemovedCount *int `json:"removed_count"`
		FailedCount  *int `json:"failed_count"`
	}
	TopCounts struct {
		CapturedCount *int `json:"captured_count"`
	}
)

// FreshnessKind is how old one data kind is (G1).
type FreshnessKind struct {
	ReadAt       *string `json:"read_at"`
	DueAt        *string `json:"due_at"`
	BlockedUntil *string `json:"blocked_until"`
	LastError    *Code   `json:"last_error"`
}

// PlaysFreshness adds the newest stored play.
type PlaysFreshness struct {
	FreshnessKind
	NewestItemAt *string `json:"newest_item_at"`
}

// PlaylistsFreshness adds when the playlist list and the least recently
// read playlist were read.
type PlaylistsFreshness struct {
	FreshnessKind
	ListReadAt       *string `json:"list_read_at"`
	OldestItemReadAt *string `json:"oldest_item_read_at"`
}

// Backup is one database backup file.
type Backup struct {
	Path   string  `json:"path"`
	Date   string  `json:"date"`
	MadeAt *string `json:"made_at"`
	Bytes  int64   `json:"bytes"`
}

// ArtistDetailsFreshness is the state of artist lookups.
type ArtistDetailsFreshness struct {
	Pending int  `json:"pending"`
	Paused  bool `json:"paused"`
}
