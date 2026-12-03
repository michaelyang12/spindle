package contract

import (
	"slices"
	"strings"
)

// Arg is a positional argument of a command.
type Arg struct {
	Name         string `json:"name"`
	Required     bool   `json:"required"`
	Variadic     bool   `json:"variadic"`
	AcceptsStdin bool   `json:"accepts_stdin"`
	ValueType    string `json:"value_type"`
}

// BucketUse is a quota bucket a command may spend, and when.
type BucketUse struct {
	Bucket string `json:"bucket"`
	When   string `json:"when"`
}

// SpotifyEffects says whether and how a command calls Spotify.
type SpotifyEffects struct {
	Calls           string      `json:"calls"`
	Buckets         []BucketUse `json:"buckets"`
	GatedByBackoffs bool        `json:"gated_by_backoffs"`
}

// DBEffects says how a command uses the database (G9).
type DBEffects struct {
	Access    string `json:"access"`
	MustExist bool   `json:"must_exist"`
	Creates   bool   `json:"creates"`
	Migrates  bool   `json:"migrates"`
}

// Effects is what a command may do (guarantee G3).
type Effects struct {
	Spotify              SpotifyEffects `json:"spotify"`
	DB                   DBEffects      `json:"db"`
	Lock                 *string        `json:"lock"`
	ReadsKinds           []string       `json:"reads_kinds"`
	Idempotency          []string       `json:"idempotency"`
	RequiresConfirmation bool           `json:"requires_confirmation"`
	UserOnly             bool           `json:"user_only"`
}

// CommandSpec is the contract's description of one runnable command. The
// manifest adds what cobra knows (summary, flags).
type CommandSpec struct {
	Path         string
	Args         []Arg
	Effects      Effects
	InputSchemas []string
	Outputs      []string // output schema names
	JSONExempt   bool
	Codes        []Code // command-specific codes; common ones are added
}

// Spec builders keep the table below readable.
func local() SpotifyEffects { return SpotifyEffects{Calls: "none", Buckets: []BucketUse{}} }

func calls(kind string, b ...BucketUse) SpotifyEffects {
	return SpotifyEffects{Calls: kind, Buckets: b, GatedByBackoffs: true}
}

func always(bucket string) BucketUse { return BucketUse{bucket, "always"} }

var (
	noDB      = DBEffects{Access: "none"}
	readDB    = DBEffects{Access: "read", MustExist: true}
	writeDB   = DBEffects{Access: "write", MustExist: true}
	syncLock  = ptr("sync")
	tokenLock = ptr("token")
)

func ptr[T any](v T) *T { return &v }

func arg(name, typ string, required bool) Arg {
	return Arg{Name: name, Required: required, ValueType: typ}
}

func args(a ...Arg) []Arg { return a }

func variadic(a Arg) Arg { a.Variadic = true; return a }

func stdin(a Arg) Arg { a.AcceptsStdin = true; return a }

var (
	readOnly   = []string{"read_only"}
	repeatable = []string{"repeatable"}
	allKinds   = []string{"plays", "saved_tracks", "saved_albums", "followed_artists", "playlists", "top", "artist_details"}
	libKinds   = []string{"saved_tracks", "saved_albums", "followed_artists", "playlists"}
)

var (
	planProblems = []Code{JSONSyntax, UnknownField, MissingField, InvalidType, InvalidValue, VersionUnsupported,
		InvalidURI, KindMismatch, LocalTrackNotAllowed, DuplicateTrack, DuplicatePlaylist, PositionOutOfRange,
		PositionWithUnavailable, ReorderMismatch, CopiesNeedAllCopies, TrackNotInPlaylist, RenameWithoutChange,
		OpOnDeletedPlaylist, OpOnCreatedPlaylist, NotDeleted, InvalidInput}
	lineProblems = []Code{JSONSyntax, UnknownField, MissingField, InvalidType, InvalidValue, CommentNotAllowed,
		LineTooLong, VersionUnsupported, VersionMixed, InvalidInput}
	spotifyCodes = []Code{BackedOff, RateLimited, QuotaExceeded, AuthRequired, ConfigMissing, ConfigInvalid,
		Forbidden, SpotifyUnavailable}
	tagWriteCodes = append(slices.Clone(lineProblems), NotFound, Ambiguous, KindMismatch, UnknownTag,
		InvalidTagName, ReasonRequired, NoChanges, MultipleEnergy, AddRemoveOverlap, DuplicateSubject)
)

func codes(groups ...[]Code) []Code {
	var out []Code
	for _, g := range groups {
		out = append(out, g...)
	}
	return out
}

// Commands lists every runnable command. Paths are command words joined by
// spaces. TestCommandsMatchCobra keeps it in step with the CLI.
var Commands = []CommandSpec{
	{Path: "audit", Effects: Effects{Spotify: local(), DB: readDB, ReadsKinds: libKinds, Idempotency: readOnly},
		Outputs: []string{"audit"}},
	{Path: "auth login", Effects: Effects{Spotify: calls("read", always("account")), DB: noDB, Lock: tokenLock,
		ReadsKinds: []string{}, Idempotency: repeatable, RequiresConfirmation: true, UserOnly: true},
		Outputs: []string{"auth.status"}, Codes: []Code{ConfigMissing, ConfigInvalid, Forbidden, Locked, SpotifyUnavailable}},
	{Path: "auth logout", Effects: Effects{Spotify: local(), DB: noDB, Lock: tokenLock, ReadsKinds: []string{},
		Idempotency: repeatable, RequiresConfirmation: true}, Outputs: []string{"auth.logout"}, Codes: []Code{Locked}},
	{Path: "auth status", Effects: Effects{Spotify: calls("read", always("account")), DB: DBEffects{Access: "write"},
		Lock: tokenLock, ReadsKinds: []string{}, Idempotency: readOnly}, Outputs: []string{"auth.status"},
		Codes: []Code{BackedOff, RateLimited, QuotaExceeded, ConfigInvalid, Locked}},
	{Path: "completion", Args: args(arg("shell", "choice", true)), Effects: Effects{Spotify: local(), DB: noDB,
		ReadsKinds: []string{}, Idempotency: readOnly}, Outputs: []string{}, JSONExempt: true},
	{Path: "config", Effects: Effects{Spotify: local(), DB: noDB, ReadsKinds: []string{}, Idempotency: readOnly},
		Outputs: []string{"config"}, Codes: []Code{ConfigInvalid}},
	{Path: "config set", Args: args(arg("key", "key", true), arg("value", "value", true)), Effects: Effects{Spotify: local(),
		DB: noDB, ReadsKinds: []string{}, Idempotency: repeatable, RequiresConfirmation: true},
		Outputs: []string{"config.change"}, Codes: []Code{InvalidInput, ConfigInvalid}},
	{Path: "config unset", Args: args(arg("key", "key", true)), Effects: Effects{Spotify: local(), DB: noDB,
		ReadsKinds: []string{}, Idempotency: repeatable, RequiresConfirmation: true},
		Outputs: []string{"config.change"}, Codes: []Code{InvalidInput, ConfigInvalid}},
	{Path: "contract", Effects: Effects{Spotify: local(), DB: noDB, ReadsKinds: []string{}, Idempotency: readOnly},
		Outputs: []string{"contract"}},
	{Path: "contract schema", Args: args(arg("name", "string", true)), Effects: Effects{Spotify: local(), DB: noDB,
		ReadsKinds: []string{}, Idempotency: readOnly}, Outputs: []string{"contract.schema"}, Codes: []Code{NotFound}},
	{Path: "export", Effects: Effects{Spotify: local(), DB: readDB, ReadsKinds: []string{}, Idempotency: readOnly},
		Outputs: []string{"export", "export.write"}, Codes: []Code{OutputExists, InvalidInput}},
	{Path: "migrate", Effects: Effects{Spotify: local(), DB: DBEffects{Access: "write", Migrates: true}, Lock: syncLock,
		ReadsKinds: []string{}, Idempotency: repeatable, RequiresConfirmation: true}, Outputs: []string{"migrate"},
		Codes: []Code{Locked}},
	{Path: "find", Args: args(variadic(arg("words", "query", true))), Effects: Effects{Spotify: local(), DB: readDB,
		ReadsKinds: libKinds, Idempotency: readOnly}, Outputs: []string{"find"}, Codes: []Code{KindMismatch}},
	{Path: "help", Args: args(variadic(arg("topic", "topic", false))), Effects: Effects{Spotify: local(), DB: noDB,
		ReadsKinds: []string{}, Idempotency: readOnly}, Outputs: []string{"help"}, Codes: []Code{UnknownHelpTopic}},
	{Path: "note", Args: args(variadic(stdin(arg("subjects", "subject", true))), arg("text", "string", true)),
		Effects:      Effects{Spotify: local(), DB: writeDB, ReadsKinds: []string{}, Idempotency: repeatable},
		InputSchemas: []string{"urn:spindle:subject-line:1"}, Outputs: []string{"note.write"},
		Codes: codes(lineProblems, []Code{NotFound, Ambiguous, KindMismatch})},
	{Path: "plan apply", Args: args(stdin(arg("file", "path", true))), Effects: Effects{Spotify: calls("write",
		always("playlists"), BucketUse{"library", "plans that delete or restore playlists"}), DB: writeDB, Lock: syncLock,
		ReadsKinds: []string{"playlists"}, Idempotency: []string{"replay", "resumable"}, RequiresConfirmation: true},
		InputSchemas: []string{"urn:spindle:plan:1"}, Outputs: []string{"plan.apply"},
		Codes: codes(planProblems, spotifyCodes, []Code{NotFound, Ambiguous, NotChecked, CheckSuperseded, CheckExpired,
			CheckMismatch, PlaylistChangedSinceCheck, ResumeConflict, NotManaged, PlaylistNotInLibrary, PlaylistDeleted,
			CreateNameTaken, CreatePending, StaleRead, Locked, UnsupportedPlatform})},
	{Path: "plan check", Args: args(stdin(arg("file", "path", true))), Effects: Effects{Spotify: calls("read",
		always("playlists"), BucketUse{"catalog", "tracks not stored locally"}), DB: writeDB, ReadsKinds: []string{"playlists"},
		Idempotency: []string{"append"}}, InputSchemas: []string{"urn:spindle:plan:1"}, Outputs: []string{"plan.check"},
		Codes: codes(planProblems, spotifyCodes, []Code{NotFound, Ambiguous, NotManaged, PlaylistNotInLibrary,
			PlaylistDeleted, CreateNameTaken, StaleRead})},
	{Path: "plan log", Effects: Effects{Spotify: local(), DB: readDB, ReadsKinds: []string{}, Idempotency: readOnly},
		Outputs: []string{"plan.log"}},
	{Path: "playlist ls", Effects: Effects{Spotify: local(), DB: readDB, ReadsKinds: []string{"playlists"},
		Idempotency: readOnly}, Outputs: []string{"playlist.ls"}},
	{Path: "playlist manage", Args: args(variadic(arg("playlists", "playlist", true))), Effects: Effects{Spotify: local(),
		DB: writeDB, ReadsKinds: []string{"playlists"}, Idempotency: repeatable, RequiresConfirmation: true},
		Outputs: []string{"playlist.manage"}, Codes: []Code{NotFound, Ambiguous, KindMismatch}},
	{Path: "playlist unmanage", Args: args(variadic(arg("playlists", "playlist", true))), Effects: Effects{Spotify: local(),
		DB: writeDB, ReadsKinds: []string{"playlists"}, Idempotency: repeatable},
		Outputs: []string{"playlist.manage"}, Codes: []Code{NotFound, Ambiguous, KindMismatch}},
	{Path: "profile", Effects: Effects{Spotify: local(), DB: readDB, ReadsKinds: allKinds, Idempotency: readOnly},
		Outputs: []string{"profile"}},
	{Path: "resolve", Args: args(variadic(stdin(arg("queries", "query", true)))), Effects: Effects{Spotify: calls("read",
		BucketUse{"catalog", "queries the library does not answer"}), DB: DBEffects{Access: "write", MustExist: true},
		ReadsKinds: libKinds, Idempotency: repeatable}, InputSchemas: []string{"urn:spindle:resolve-line:1"},
		Outputs: []string{"resolve"}, Codes: codes(lineProblems, spotifyCodes, []Code{RunCap, KindMismatch})},
	{Path: "schedule install", Effects: Effects{Spotify: local(), DB: noDB, ReadsKinds: []string{}, Idempotency: repeatable,
		RequiresConfirmation: true}, Outputs: []string{"schedule"}, Codes: []Code{UnsupportedPlatform, ConfigMissing}},
	{Path: "schedule status", Effects: Effects{Spotify: local(), DB: noDB, ReadsKinds: []string{}, Idempotency: readOnly},
		Outputs: []string{"schedule"}},
	{Path: "schedule uninstall", Effects: Effects{Spotify: local(), DB: noDB, ReadsKinds: []string{}, Idempotency: repeatable,
		RequiresConfirmation: true}, Outputs: []string{"schedule"}, Codes: []Code{UnsupportedPlatform}},
	{Path: "schema", Args: args(arg("table", "string", false)), Effects: Effects{Spotify: local(), DB: readDB,
		ReadsKinds: []string{}, Idempotency: readOnly}, Outputs: []string{"schema"}, Codes: []Code{NotFound}},
	{Path: "show", Args: args(arg("subject", "subject", true)), Effects: showEffects, Outputs: showOutputs, Codes: showCodes},
	{Path: "show album", Args: args(arg("ref", "subject", true)), Effects: showEffects, Outputs: []string{"show.album"}, Codes: showCodes},
	{Path: "show artist", Args: args(arg("ref", "subject", true)), Effects: showEffects, Outputs: []string{"show.artist"}, Codes: showCodes},
	{Path: "show playlist", Args: args(arg("ref", "playlist", true)), Effects: showEffects, Outputs: []string{"show.playlist"}, Codes: showCodes},
	{Path: "show track", Args: args(arg("ref", "subject", true)), Effects: showEffects, Outputs: []string{"show.track"}, Codes: showCodes},
	{Path: "sql", Args: args(arg("query", "sql", true)), Effects: Effects{Spotify: local(), DB: readDB,
		ReadsKinds: []string{}, Idempotency: readOnly}, Outputs: []string{"sql"}, Codes: []Code{InvalidQuery}},
	{Path: "sync", Effects: Effects{Spotify: calls("read", always("plays"), BucketUse{"library", "when due or named"},
		BucketUse{"playlists", "when due or named"}, BucketUse{"top", "when due or named"},
		BucketUse{"catalog", "artist lookups, at most 100 a run"}, BucketUse{"account", "when the user is not stored yet"}),
		DB: DBEffects{Access: "write", Creates: true, Migrates: true}, Lock: syncLock, ReadsKinds: allKinds,
		Idempotency: []string{"resumable"}}, Outputs: []string{"sync"},
		Codes: codes(spotifyCodes, []Code{Locked, UnsupportedPlatform})},
	{Path: "sync status", Effects: Effects{Spotify: local(), DB: readDB, ReadsKinds: allKinds, Idempotency: readOnly},
		Outputs: []string{"sync.status"}},
	{Path: "tag add", Args: args(variadic(stdin(arg("subjects", "subject", true))), variadic(arg("tags", "tag", true))),
		Effects: tagEffects, InputSchemas: []string{"urn:spindle:subject-line:1"}, Outputs: []string{"tag.write"}, Codes: tagWriteCodes},
	{Path: "tag apply", Args: args(stdin(arg("file", "path", true))), Effects: tagEffects,
		InputSchemas: []string{"urn:spindle:tag-apply-line:1"}, Outputs: []string{"tag.write"}, Codes: tagWriteCodes},
	{Path: "tag ls", Args: args(variadic(arg("tags", "tag", false))), Effects: Effects{Spotify: local(), DB: readDB,
		ReadsKinds: []string{}, Idempotency: readOnly}, Outputs: []string{"tag.ls"}, Codes: []Code{UnknownTag}},
	{Path: "tag rm", Args: args(variadic(stdin(arg("subjects", "subject", true))), variadic(arg("tags", "tag", true))),
		Effects: tagEffects, InputSchemas: []string{"urn:spindle:subject-line:1"}, Outputs: []string{"tag.write"}, Codes: tagWriteCodes},
	{Path: "top artists", Effects: topEffects, Outputs: []string{"top.artists"}, Codes: []Code{NoDataYet}},
	{Path: "top tags", Effects: topEffects, Outputs: []string{"top.tags"}, Codes: []Code{NoDataYet}},
	{Path: "top tracks", Effects: topEffects, Outputs: []string{"top.tracks"}, Codes: []Code{NoDataYet}},
	{Path: "undo", Args: args(arg("playlist", "playlist", false)), Effects: Effects{Spotify: calls("read", always("playlists")),
		DB: writeDB, ReadsKinds: []string{"playlists"}, Idempotency: repeatable}, Outputs: []string{"undo"},
		Codes: codes(spotifyCodes, []Code{NothingToUndo, NoApplyChangedPlaylist, OutputExists, NotFound, Ambiguous, StaleRead})},
	{Path: "version", Effects: Effects{Spotify: local(), DB: DBEffects{Access: "read"}, ReadsKinds: []string{},
		Idempotency: readOnly}, Outputs: []string{"version"}},
	{Path: "vocab add", Args: args(arg("tag", "tag", true)), Effects: vocabEffects(true), Outputs: []string{"vocab.change"},
		Codes: []Code{Conflict, InvalidTagName}},
	{Path: "vocab alias", Args: args(arg("alias", "tag", true), arg("tag", "tag", true)), Effects: vocabEffects(false),
		Outputs: []string{"vocab.change"}, Codes: []Code{UnknownTag, Conflict, InvalidTagName}},
	{Path: "vocab ls", Effects: Effects{Spotify: local(), DB: readDB, ReadsKinds: []string{}, Idempotency: readOnly},
		Outputs: []string{"vocab.ls"}},
	{Path: "vocab rename", Args: args(arg("tag", "tag", true), arg("new_name", "tag", true)), Effects: vocabEffects(true),
		Outputs: []string{"vocab.change"}, Codes: []Code{UnknownTag, Conflict, InvalidTagName, ReasonRequired}},
	{Path: "vocab rm", Args: args(arg("tag", "tag", true)), Effects: vocabEffects(true), Outputs: []string{"vocab.change"},
		Codes: []Code{UnknownTag, Conflict, ReasonRequired}},
	{Path: "vocab unalias", Args: args(arg("alias", "tag", true)), Effects: vocabEffects(false),
		Outputs: []string{"vocab.change"}, Codes: []Code{UnknownTag}},
}

var (
	showEffects = Effects{Spotify: local(), DB: readDB, ReadsKinds: allKinds, Idempotency: readOnly}
	showOutputs = []string{"show.album", "show.artist", "show.playlist", "show.track"}
	showCodes   = []Code{NotFound, Ambiguous, KindMismatch}
	tagEffects  = Effects{Spotify: local(), DB: writeDB, ReadsKinds: []string{}, Idempotency: repeatable}
	topEffects  = Effects{Spotify: local(), DB: readDB, ReadsKinds: []string{"top"}, Idempotency: readOnly}
)

func vocabEffects(confirm bool) Effects {
	return Effects{Spotify: local(), DB: writeDB, ReadsKinds: []string{}, Idempotency: repeatable, RequiresConfirmation: confirm}
}

// FindCommand returns the spec for a command path ("plan apply").
func FindCommand(path string) (CommandSpec, bool) {
	i := slices.IndexFunc(Commands, func(c CommandSpec) bool { return c.Path == path })
	if i < 0 {
		return CommandSpec{}, false
	}
	return Commands[i], true
}

// ErrorCodes returns every code the command can fail with, the common ones
// included, sorted and unique.
func (c CommandSpec) ErrorCodes() []Code {
	all := append([]Code{Usage, Internal, Interrupted}, c.Codes...)
	if c.Effects.DB.MustExist {
		all = append(all, NoDatabase, DBMigrationRequired, DBSchemaNewer)
	}
	if c.Effects.DB.Access == "write" {
		all = append(all, Busy)
	}
	if c.Effects.Lock != nil {
		all = append(all, Locked)
	}
	slices.Sort(all)
	return slices.Compact(all)
}

// Words returns the command path as words.
func (c CommandSpec) Words() []string { return strings.Fields(c.Path) }
