package contract

import (
	"maps"
	"slices"
)

// Code is an error or problem code (docs/contract/errors.md).
type Code string

// Exit classes and their process exit codes.
const (
	ExitOK          = 0
	ExitInternal    = 1
	ExitUsage       = 2
	ExitNotFound    = 3
	ExitAuthConfig  = 4
	ExitConflict    = 5
	ExitVersionSkew = 6
	ExitUnsupported = 69
	ExitRetryLater  = 75
	ExitInterrupted = 130
)

// ExitClass names what an exit code means.
type ExitClass struct {
	ExitCode    int    `json:"exit_code"`
	Class       string `json:"class"`
	Description string `json:"description"`
}

// ExitClasses is the exit-code table, ordered by exit code.
var ExitClasses = []ExitClass{
	{ExitOK, "success", "The command did what was asked; the result document is on stdout."},
	{ExitInternal, "internal", "A bug or an unclassified failure."},
	{ExitUsage, "usage", "Bad arguments or flags, or input that is invalid: fix the invocation or the input."},
	{ExitNotFound, "not_found", "Something named does not exist or is ambiguous, or there is no data yet."},
	{ExitAuthConfig, "auth_config", "Login or configuration is needed, or the account is not allowed."},
	{ExitConflict, "conflict", "The request conflicts with stored state (a check, a file, a playlist's state)."},
	{ExitVersionSkew, "version_skew", "The database and this binary are at different schema versions."},
	{ExitUnsupported, "unsupported", "Not supported on this platform."},
	{ExitRetryLater, "retry_later", "Try again later; error.retry says when."},
	{ExitInterrupted, "interrupted", "Stopped by SIGINT or SIGTERM; writes are resumable."},
}

// Error codes. Problem codes for invalid input (exit 2) follow the error
// codes they share a class with.
const (
	Internal Code = "internal"

	Usage            Code = "usage"
	UnknownHelpTopic Code = "unknown_help_topic"
	KindMismatch     Code = "kind_mismatch"
	InvalidInput     Code = "invalid_input"
	InvalidQuery     Code = "invalid_query"

	JSONSyntax              Code = "json_syntax"
	UnknownField            Code = "unknown_field"
	MissingField            Code = "missing_field"
	InvalidType             Code = "invalid_type"
	InvalidValue            Code = "invalid_value"
	CommentNotAllowed       Code = "comment_not_allowed"
	LineTooLong             Code = "line_too_long"
	VersionUnsupported      Code = "version_unsupported"
	VersionMixed            Code = "version_mixed"
	InvalidURI              Code = "invalid_uri"
	LocalTrackNotAllowed    Code = "local_track_not_allowed"
	DuplicateTrack          Code = "duplicate_track"
	DuplicatePlaylist       Code = "duplicate_playlist"
	DuplicateSubject        Code = "duplicate_subject"
	PositionOutOfRange      Code = "position_out_of_range"
	PositionWithUnavailable Code = "position_with_unavailable"
	ReorderMismatch         Code = "reorder_mismatch"
	CopiesNeedAllCopies     Code = "copies_need_all_copies"
	TrackNotInPlaylist      Code = "track_not_in_playlist"
	RenameWithoutChange     Code = "rename_without_change"
	OpOnDeletedPlaylist     Code = "op_on_deleted_playlist"
	OpOnCreatedPlaylist     Code = "op_on_created_playlist"
	NotDeleted              Code = "not_deleted"
	ReasonRequired          Code = "reason_required"
	NoChanges               Code = "no_changes"
	MultipleEnergy          Code = "multiple_energy"
	AddRemoveOverlap        Code = "add_remove_overlap"
	InvalidTagName          Code = "invalid_tag_name"

	NoDatabase             Code = "no_database"
	NotFound               Code = "not_found"
	Ambiguous              Code = "ambiguous"
	UnknownTag             Code = "unknown_tag"
	NoDataYet              Code = "no_data_yet"
	NothingToUndo          Code = "nothing_to_undo"
	NoApplyChangedPlaylist Code = "no_apply_changed_playlist"

	AuthRequired  Code = "auth_required"
	ConfigMissing Code = "config_missing"
	ConfigInvalid Code = "config_invalid"
	Forbidden     Code = "forbidden"

	Conflict                  Code = "conflict"
	OutputExists              Code = "output_exists"
	NotChecked                Code = "not_checked"
	CheckSuperseded           Code = "check_superseded"
	CheckExpired              Code = "check_expired"
	CheckMismatch             Code = "check_mismatch"
	PlaylistChangedSinceCheck Code = "playlist_changed_since_check"
	ResumeConflict            Code = "resume_conflict"
	NotManaged                Code = "not_managed"
	PlaylistNotInLibrary      Code = "playlist_not_in_library"
	PlaylistDeleted           Code = "playlist_deleted"
	CreateNameTaken           Code = "create_name_taken"

	DBSchemaNewer       Code = "db_schema_newer"
	DBMigrationRequired Code = "db_migration_required"

	UnsupportedPlatform Code = "unsupported_platform"

	RateLimited        Code = "rate_limited"
	QuotaExceeded      Code = "quota_exceeded"
	BackedOff          Code = "backed_off"
	Locked             Code = "locked"
	Busy               Code = "busy"
	StaleRead          Code = "stale_read"
	SpotifyUnavailable Code = "spotify_unavailable"
	CreatePending      Code = "create_pending"
	RunCap             Code = "run_cap"

	Interrupted Code = "interrupted"
)

// codeExit maps every code to its exit code. It is the whole table: a code
// missing here is a bug the tests catch.
var codeExit = map[Code]int{
	Internal: ExitInternal,

	Usage: ExitUsage, UnknownHelpTopic: ExitUsage, KindMismatch: ExitUsage, InvalidInput: ExitUsage, InvalidQuery: ExitUsage,
	JSONSyntax: ExitUsage, UnknownField: ExitUsage, MissingField: ExitUsage, InvalidType: ExitUsage, InvalidValue: ExitUsage,
	CommentNotAllowed: ExitUsage, LineTooLong: ExitUsage, VersionUnsupported: ExitUsage, VersionMixed: ExitUsage,
	InvalidURI: ExitUsage, LocalTrackNotAllowed: ExitUsage, DuplicateTrack: ExitUsage, DuplicatePlaylist: ExitUsage,
	DuplicateSubject: ExitUsage, PositionOutOfRange: ExitUsage, PositionWithUnavailable: ExitUsage, ReorderMismatch: ExitUsage,
	CopiesNeedAllCopies: ExitUsage, TrackNotInPlaylist: ExitUsage, RenameWithoutChange: ExitUsage,
	OpOnDeletedPlaylist: ExitUsage, OpOnCreatedPlaylist: ExitUsage, NotDeleted: ExitUsage, ReasonRequired: ExitUsage,
	NoChanges: ExitUsage, MultipleEnergy: ExitUsage, AddRemoveOverlap: ExitUsage, InvalidTagName: ExitUsage,

	NoDatabase: ExitNotFound, NotFound: ExitNotFound, Ambiguous: ExitNotFound, UnknownTag: ExitNotFound,
	NoDataYet: ExitNotFound, NothingToUndo: ExitNotFound, NoApplyChangedPlaylist: ExitNotFound,

	AuthRequired: ExitAuthConfig, ConfigMissing: ExitAuthConfig, ConfigInvalid: ExitAuthConfig, Forbidden: ExitAuthConfig,

	Conflict: ExitConflict, OutputExists: ExitConflict, NotChecked: ExitConflict, CheckSuperseded: ExitConflict,
	CheckExpired: ExitConflict, CheckMismatch: ExitConflict, PlaylistChangedSinceCheck: ExitConflict,
	ResumeConflict: ExitConflict, NotManaged: ExitConflict, PlaylistNotInLibrary: ExitConflict,
	PlaylistDeleted: ExitConflict, CreateNameTaken: ExitConflict,

	DBSchemaNewer: ExitVersionSkew, DBMigrationRequired: ExitVersionSkew,

	UnsupportedPlatform: ExitUnsupported,

	RateLimited: ExitRetryLater, QuotaExceeded: ExitRetryLater, BackedOff: ExitRetryLater, Locked: ExitRetryLater,
	Busy: ExitRetryLater, StaleRead: ExitRetryLater, SpotifyUnavailable: ExitRetryLater, CreatePending: ExitRetryLater,
	RunCap: ExitRetryLater,

	Interrupted: ExitInterrupted,
}

// ExitCode returns the exit code of c; an unknown code is internal.
func (c Code) ExitCode() int {
	if e, ok := codeExit[c]; ok {
		return e
	}
	return ExitInternal
}

// Class returns the exit class name of c.
func (c Code) Class() string {
	e := c.ExitCode()
	for _, x := range ExitClasses {
		if x.ExitCode == e {
			return x.Class
		}
	}
	return "internal"
}

// Codes returns every error and problem code, sorted.
func Codes() []Code { return slices.Sorted(maps.Keys(codeExit)) }

// CodesWithExit returns the codes that exit with e, sorted.
func CodesWithExit(e int) []Code {
	var out []Code
	for _, c := range Codes() {
		if codeExit[c] == e {
			out = append(out, c)
		}
	}
	return out
}

// Warning codes (problems with severity warning; no exit code).
const (
	PlanVersionMissing  Code = "plan_version_missing"
	NoopReorder         Code = "noop_reorder"
	NoopRename          Code = "noop_rename"
	PlanChangesNothing  Code = "plan_changes_nothing"
	ManyRequests        Code = "many_requests"
	ReadbackStale       Code = "readback_stale"
	ResultMismatch      Code = "result_mismatch"
	PruneFailed         Code = "prune_failed"
	ArtistLookupsPaused Code = "artist_lookups_paused"
	PlaysMaybeMissed    Code = "plays_maybe_missed"
	EditionMatch        Code = "edition_match"
	SavedCountMismatch  Code = "saved_count_mismatch"
	ChangedDuringRead   Code = "changed_during_read"
	BackupFailed        Code = "backup_failed"
)

// WarningCodes lists every warning code, in schema order.
var WarningCodes = []Code{
	PlanVersionMissing, NoopReorder, NoopRename, PlanChangesNothing, ManyRequests, ReadbackStale,
	ResultMismatch, PruneFailed, ArtistLookupsPaused, PlaysMaybeMissed, EditionMatch,
	SavedCountMismatch, ChangedDuringRead, BackupFailed,
}
