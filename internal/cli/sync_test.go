package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/michaelyang12/spindle/internal/contract"
	"github.com/michaelyang12/spindle/internal/fakespotify"
	"github.com/michaelyang12/spindle/internal/store"
)

// noLockWait makes sync give up on a held lock at once.
func noLockWait(t *testing.T) {
	old := lockWait
	lockWait = 0
	t.Cleanup(func() { lockWait = old })
}

// holdSyncLock takes sync.lock the way sync and plan apply do, as a plan
// apply of x.json would, until the test ends or release is called.
func (e *cliEnv) holdSyncLock() (release func()) {
	e.t.Helper()
	a := e.app(&bytes.Buffer{}, &bytes.Buffer{})
	a.argv = []string{"plan", "apply", "x.json"}
	unlock, err := a.takeSyncLock(context.Background(), 0, time.Now())
	if err != nil {
		e.t.Fatal(err)
	}
	done := false
	release = func() {
		if !done {
			done = true
			unlock()
		}
	}
	e.t.Cleanup(release)
	return release
}

// stepOf finds a step's result in a sync document.
func stepOf(t *testing.T, d syncDoc, step string) contract.SyncStepResult {
	t.Helper()
	i := slices.IndexFunc(d.Steps, func(s contract.SyncStepResult) bool { return s.Step == step })
	if i < 0 {
		t.Fatalf("no %s step in %+v", step, d.Steps)
	}
	return d.Steps[i]
}

// countAt reads a count of a decoded step result by its JSON path.
func countAt(r contract.SyncStepResult, path ...string) any {
	var v any = r.Counts
	for _, p := range path {
		m, _ := v.(map[string]any)
		v = m[p]
	}
	return v
}

// kindOf reads one data kind of decoded freshness.
func kindOf(f *contract.Freshness, kind string) map[string]any {
	m, _ := f.Kinds[kind].(map[string]any)
	return m
}

func TestSyncCompleteDocument(t *testing.T) {
	e := newCLI(t)
	e.login()
	e.seedLibrary()
	var d syncDoc
	e.docOK("sync", &d, "sync", "--backup")
	if d.Outcome != "complete" || d.Skip != nil || len(d.Steps) != 4 || d.Steps[0].Step != "plays" {
		t.Fatalf("sync = %+v", d)
	}
	lib := stepOf(t, d, "library")
	if lib.Status != "ok" || countAt(lib, "saved_tracks", "total_count") != float64(4) || countAt(lib, "followed_artists", "removed_count") != float64(0) {
		t.Fatalf("library = %+v", lib)
	}
	if pl := stepOf(t, d, "playlists"); countAt(pl, "total_count") != float64(1) || countAt(pl, "failed_count") != float64(0) {
		t.Fatalf("playlists = %+v", pl)
	}
	if d.Requests.Sent == 0 || d.Requests.ByBucket["library"] == 0 || d.ArtistLookups == nil || d.ArtistLookups.Cap != 100 {
		t.Fatalf("requests %+v, lookups %+v", d.Requests, d.ArtistLookups)
	}
	if d.Backup == nil || !strings.HasPrefix(d.Backup.Path, e.paths.BackupDir()) || d.Backup.Bytes == 0 || len(d.BackupsRemoved) != 0 {
		t.Fatalf("backup = %+v", d.Backup)
	}
	plays := kindOf(d.Freshness, "plays")
	if plays["read_at"] == nil || plays["read_at"] != plays["due_at"] || plays["newest_item_at"] == nil || plays["last_error"] != nil {
		t.Fatalf("plays freshness = %v", plays)
	}
	if pl := kindOf(d.Freshness, "playlists"); pl["list_read_at"] == nil || pl["oldest_item_read_at"] == nil {
		t.Fatalf("playlists freshness = %v", pl)
	}

	// Within the intervals a plain run reads plays only and is complete;
	// today's backup exists already.
	e.docOK("sync", &d, "sync", "--backup")
	if d.Outcome != "complete" || d.Backup != nil {
		t.Fatalf("second sync = %+v", d)
	}
	sk := stepOf(t, d, "top").Skip
	if sk == nil || sk.Reason != "not_due" || sk.DueAt == nil || sk.Code != nil {
		t.Fatalf("top skip = %+v", sk)
	}
	if top := kindOf(d.Freshness, "top"); top["due_at"] != *sk.DueAt {
		t.Fatalf("not_due due_at %s, freshness %v", *sk.DueAt, top)
	}
	before := e.fake.CountRequests("GET /v1/me/top/")
	e.ok("sync", "--only", "top")
	if n := e.fake.CountRequests("GET /v1/me/top/") - before; n != 6 {
		t.Fatalf("--only top sent %d requests", n)
	}
}

// A step error makes the run fail with that step's code; the steps it
// stops are skipped stopped_after_error, and the data is the partial.
func TestSyncStepErrorIsPartial(t *testing.T) {
	e := newCLI(t)
	e.login()
	e.seedLibrary()
	e.fake.Queue("GET", "/v1/me/tracks", fakespotify.Response{Status: 403, Body: string(fakespotify.Fixture("error_403_playlist.json"))})
	r, ej := e.failJSON("sync")
	var d syncDoc
	if r.code != exitAuth || ej.Code != contract.Forbidden || !partialOf(ej, "sync", &d) {
		t.Fatalf("sync with a 403: %d %s", r.code, r.stderr)
	}
	lib := stepOf(t, d, "library")
	if d.Outcome != "partial" || lib.Status != "error" || lib.Error.Code != "forbidden" || lib.Error.ExitCode != 4 || lib.Error.Retry != nil {
		t.Fatalf("partial = %+v, library %+v", d, lib)
	}
	if countAt(lib, "saved_tracks", "total_count") != nil || countAt(lib, "saved_tracks", "added_count") != float64(0) {
		t.Fatalf("counts the step did not reach must be null: %v", lib.Counts)
	}
	sk := stepOf(t, d, "top").Skip
	if sk == nil || sk.Reason != "stopped_after_error" || *sk.Code != "forbidden" || *sk.StoppedBy != "library" {
		t.Fatalf("top skip = %+v", sk)
	}
	if f := kindOf(d.Freshness, "saved_tracks"); f["last_error"] != "forbidden" || f["read_at"] != nil {
		t.Fatalf("saved_tracks freshness = %v", f)
	}
	var st syncStatusDoc
	e.docOK("sync.status", &st, "sync", "status")
	if la := st.LastAttempt; la == nil || la.Outcome != "partial" || *la.ErrorCode != "forbidden" {
		t.Fatalf("last_attempt = %+v", st.LastAttempt)
	}
}

// A short Retry-After and a 5xx are waited out in process (waits); a long
// rate limit fails its step, records a back-off and stops the run.
func TestSyncRateLimitWaitsAndBackoff(t *testing.T) {
	e := newCLI(t)
	e.login()
	e.seedLibrary()
	e.fake.Queue("GET", "/v1/me/player/recently-played", fakespotify.Response{Status: 502, Body: `{"error":{"status":502,"message":"Bad gateway"}}`})
	e.fake.Queue("GET", "/v1/me/tracks", fakespotify.Response{Status: 429, Body: rateLimit429, Header: map[string]string{"Retry-After": "1"}})
	e.fake.Queue("GET", "/v1/me/playlists", fakespotify.Response{Status: 429, Body: rateLimit429, Header: map[string]string{"Retry-After": "7200"}})
	r, ej := e.failJSON("sync")
	var d syncDoc
	if r.code != exitRateLimit || ej.Code != contract.RateLimited || ej.Retry == nil || !partialOf(ej, "sync", &d) {
		t.Fatalf("rate-limited sync: %d %s", r.code, r.stderr)
	}
	if d.Outcome != "partial" || stepOf(t, d, "library").Status != "ok" || stepOf(t, d, "playlists").Status != "error" {
		t.Fatalf("steps = %+v", d.Steps)
	}
	sk := stepOf(t, d, "top").Skip
	if sk == nil || sk.Reason != "stopped_after_rate_limit" || *sk.Code != "rate_limited" || sk.Backoff == nil || sk.Backoff.Scope != "all" ||
		*sk.Backoff.RetryAfterSeconds != 7200 || sk.Backoff.Source != "header" || *sk.StoppedBy != "playlists" {
		t.Fatalf("top skip = %+v", sk)
	}
	if len(d.Waits) != 2 || d.Waits[0].Step != "plays" || d.Waits[0].Cause != "spotify_unavailable" || *d.Waits[0].HTTPStatus != 502 ||
		d.Waits[1].Step != "library" || d.Waits[1].Cause != "rate_limited" || *d.Waits[1].Bucket != "library" || d.Waits[1].WaitMS != 1000 {
		t.Fatalf("waits = %+v", d.Waits)
	}
	// The next run is held back: every step backed_off, nothing sent.
	before := len(e.fake.RequestLog())
	r, ej = e.failJSON("sync")
	if r.code != exitRateLimit || ej.Code != contract.BackedOff || !partialOf(ej, "sync", &d) || len(e.fake.RequestLog()) != before {
		t.Fatalf("sync during back-off: %d %s", r.code, r.stderr)
	}
	if d.Outcome != "none" || d.ArtistLookups != nil || stepOf(t, d, "plays").Skip.Reason != "backed_off" {
		t.Fatalf("held-back run = %+v", d)
	}
	if !slices.ContainsFunc(ej.Actions, func(a contract.Action) bool { return a.Kind == "override" && slices.Contains(a.Argv, "--force") }) {
		t.Fatalf("no --force override: %+v", ej.Actions)
	}
}

// A quota error pauses only its bucket: later runs skip that step (failing
// with backed_off, exit 75) and run the rest; plan check, which reads
// playlists, is not blocked by a library quota.
func TestQuotaPausesOnlyItsBucket(t *testing.T) {
	e := newCLI(t)
	e.login()
	e.seedLibrary()
	e.fake.Queue("GET", "/v1/me/tracks", fakespotify.Response{Status: 429, Body: string(fakespotify.Fixture("error_429_quota.json")), Header: map[string]string{"Retry-After": "7200"}})
	if r := e.fail("sync"); r.code != exitRateLimit || !strings.Contains(r.stderr, "quota exceeded (library)") {
		t.Fatalf("first sync: %d %s", r.code, r.stderr)
	}
	before := e.fake.CountRequests("GET /v1/me/tracks")
	r, ej := e.failJSON("sync")
	var d syncDoc
	if r.code != exitRateLimit || ej.Code != contract.BackedOff || !partialOf(ej, "sync", &d) || e.fake.CountRequests("GET /v1/me/tracks") != before {
		t.Fatalf("second sync: %d %s", r.code, r.stderr)
	}
	if d.Outcome != "partial" || stepOf(t, d, "plays").Status != "ok" || stepOf(t, d, "library").Skip.Reason != "backed_off" {
		t.Fatalf("second sync = %+v", d.Steps)
	}
	if r := e.fail("sync", "--only", "library"); r.code != exitRateLimit || !strings.Contains(r.stderr, "fix: spindle sync --only library --force") {
		t.Fatalf("sync --only library: %d %s", r.code, r.stderr)
	}
	var st syncStatusDoc
	e.docOK("sync.status", &st, "sync", "status")
	if len(st.Backoffs) != 1 || *st.Backoffs[0].Bucket != "library" || *st.Backoffs[0].Cause != "quota_exceeded" ||
		!slices.Equal(st.Backoffs[0].Blocks.Steps, []string{"library"}) || !slices.Equal(st.Backoffs[0].Blocks.Commands, []string{"plan apply", "sync"}) {
		t.Fatalf("status backoffs = %+v", st.Backoffs)
	}
	if text := e.ok("sync", "status"); !strings.Contains(text, "library until") {
		t.Fatalf("status text:\n%s", text)
	}
	e.ok("playlist", "manage", sundayID)
	p := e.writePlan("p.json", map[string]any{"ops": []map[string]any{{"op": "rename", "playlist": sundayID, "name": "Sunday Slower"}}})
	e.ok("plan", "check", p)
	// A plan that deletes needs the library bucket too.
	del := e.writePlan("d.json", map[string]any{"ops": []map[string]any{{"op": "delete", "playlist": sundayID}}})
	e.ok("plan", "check", del)
	if r := e.fail("plan", "apply", del); r.code != exitRateLimit || !strings.Contains(r.stderr, "not calling Spotify") {
		t.Fatalf("apply of a delete during a library quota: %d %s", r.code, r.stderr)
	}
}

// While another process holds sync.lock, --skip-if-locked exits 0 with
// outcome none and is not an attempt; without it sync fails with locked,
// naming the holder, and that failure is an attempt.
func TestSyncSkipIfLocked(t *testing.T) {
	e := newCLI(t)
	e.login()
	e.seedLibrary()
	e.ok("sync")
	noLockWait(t)
	release := e.holdSyncLock()
	var d syncDoc
	e.docOK("sync", &d, "sync", "--skip-if-locked", "--backup")
	if d.Outcome != "none" || d.Skip == nil || d.Skip.Reason != "locked" || len(d.Steps) != 0 || d.Backup != nil {
		t.Fatalf("skipped run = %+v", d)
	}
	if h := d.Skip.Holder; h == nil || h.Command != "plan apply" || h.PID != os.Getpid() || !slices.Equal(h.Argv, []string{"spindle", "plan", "apply", "x.json"}) {
		t.Fatalf("holder = %+v", d.Skip.Holder)
	}
	if kindOf(d.Freshness, "plays")["read_at"] == nil {
		t.Fatalf("freshness of a skipped run = %+v", d.Freshness)
	}
	var st syncStatusDoc
	e.docOK("sync.status", &st, "sync", "status")
	if st.LastAttempt == nil || st.LastAttempt.Outcome != "complete" {
		t.Fatalf("a skipped run is not an attempt: %+v", st.LastAttempt)
	}
	if r := e.run("sync", "--skip-if-locked", "--quiet"); r.code != 0 || !strings.Contains(r.stderr, "skipped: another spindle sync or plan apply is running (plan apply, pid") {
		t.Fatalf("text skip: %d %s", r.code, r.stderr)
	}

	// Without --skip-if-locked, --quiet included, the run fails.
	r, ej := e.failJSON("sync", "--quiet")
	holder, _ := ej.Details["holder"].(map[string]any)
	if r.code != exitRateLimit || ej.Code != contract.Locked || ej.Details["lock"] != "sync" || holder["command"] != "plan apply" || ej.Retry == nil {
		t.Fatalf("locked sync: %d %s", r.code, r.stderr)
	}
	if !partialOf(ej, "sync", &d) || d.Skip == nil || d.Outcome != "none" {
		t.Fatalf("locked partial = %+v", ej.Partial)
	}
	e.docOK("sync.status", &st, "sync", "status")
	if st.LastAttempt.Outcome != "none" || *st.LastAttempt.ErrorCode != "locked" {
		t.Fatalf("last_attempt after a locked run = %+v", st.LastAttempt)
	}
	if !st.Lock.Held || st.Lock.Holder == nil || st.Lock.Holder.Command != "plan apply" {
		t.Fatalf("lock = %+v", st.Lock)
	}
	release()
	e.docOK("sync.status", &st, "sync", "status")
	if st.Lock.Held || st.Lock.Holder != nil {
		t.Fatalf("lock after release = %+v", st.Lock)
	}
	e.docOK("sync", &d, "sync", "--skip-if-locked")
	if d.Skip != nil || d.Outcome != "complete" {
		t.Fatalf("unlocked run = %+v", d)
	}
}

func TestSyncStatusDocument(t *testing.T) {
	e := newCLI(t)
	r := e.fail("sync", "status")
	if !strings.Contains(r.stderr, "fix: spindle sync") {
		t.Fatalf("status before sync: %s", r.stderr)
	}
	e.login()
	e.seedLibrary()
	e.ok("sync", "--backup")
	e.fake.Queue("GET", "/v1/me/tracks", fakespotify.Response{Status: 429, Body: string(fakespotify.Fixture("error_429_quota.json")), Header: map[string]string{"Retry-After": "7200"}})
	e.fail("sync", "--only", "library")
	e.holdSyncLock()
	var st syncStatusDoc
	e.docOK("sync.status", &st, "sync", "status")
	if st.Account == nil || st.Account.UserID != fakespotify.MeID || *st.Account.DisplayName != "Spindle Tester" {
		t.Fatalf("account = %+v", st.Account)
	}
	if len(st.Steps) != 4 || st.Steps[1].LastRun == nil || st.Steps[1].LastRun.Error == nil || st.Steps[1].LastRun.Error.Code != "quota_exceeded" ||
		st.Steps[0].LastRun == nil || st.Steps[0].LastRun.Status != "ok" {
		t.Fatalf("steps = %+v", st.Steps)
	}
	if la := st.LastAttempt; la == nil || la.Outcome != "none" || *la.ErrorCode != "quota_exceeded" {
		t.Fatalf("last_attempt = %+v", st.LastAttempt)
	}
	if b := st.Backoffs; len(b) != 1 || b[0].Scope != "bucket" || b[0].Source != "header" || *b[0].RetryAfterSeconds != 7200 || b[0].RecordedAt == nil {
		t.Fatalf("backoffs = %+v", st.Backoffs)
	}
	if h := st.Lock.Holder; !st.Lock.Held || h == nil || h.PID != os.Getpid() {
		t.Fatalf("lock = %+v", st.Lock)
	}
	if len(st.Backups) != 1 || st.Backups[0].MadeAt == nil || st.Backups[0].Date != time.Now().Format("2006-01-02") {
		t.Fatalf("backups = %+v", st.Backups)
	}
	if fi, err := os.Stat(st.Backups[0].Path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("backup file: %v %v", fi, err)
	}
	if st.Database.Path != e.paths.DBFile() || st.Database.Bytes == 0 || st.Database.SchemaVersion != store.SchemaVersion() || st.Database.SupportedVersion != store.SchemaVersion() {
		t.Fatalf("database = %+v", st.Database)
	}
	if s := st.Schedule; s.Platform != "darwin" || *s.Mechanism != "launchd" || *s.Installed || s.LogPath != e.paths.LogFile() {
		t.Fatalf("schedule = %+v", st.Schedule)
	}
	if len(st.Policy.Steps) != 4 || st.Policy.Steps[1].MinIntervalSeconds != 43200 {
		t.Fatalf("policy = %+v", st.Policy)
	}
	// meta.freshness holds every kind.
	var doc struct {
		Meta struct {
			Freshness contract.Freshness `json:"freshness"`
		} `json:"meta"`
	}
	if err := json.Unmarshal([]byte(e.ok("sync", "status", "--json")), &doc); err != nil {
		t.Fatal(err)
	}
	lib := kindOf(&doc.Meta.Freshness, "saved_albums")
	if len(doc.Meta.Freshness.Kinds) != 7 || lib["last_error"] != "quota_exceeded" || lib["blocked_until"] == nil || lib["read_at"] == nil {
		t.Fatalf("meta.freshness = %+v", doc.Meta.Freshness)
	}
	e.goos = "linux"
	e.docOK("sync.status", &st, "sync", "status")
	if s := st.Schedule; *s.Mechanism != "cron" || s.Supported || s.Installed != nil {
		t.Fatalf("linux schedule = %+v", st.Schedule)
	}
	out := e.ok("sync", "status")
	for _, want := range []string{"STEP", "library", "ok", "3 plays", "error: quota_exceeded", "last backup", "schedule", "plan apply is running"} {
		if !strings.Contains(out, want) {
			t.Errorf("sync status missing %q:\n%s", want, out)
		}
	}
}

func TestSyncQuietLog(t *testing.T) {
	e := newCLI(t)
	e.login()
	e.seedLibrary()
	e.ok("sync")
	e.fake.Queue("GET", "/v1/me/tracks", fakespotify.Response{Status: 429, Body: string(fakespotify.Fixture("error_429.json")), Header: map[string]string{"Retry-After": "600"}})
	r := e.run("sync", "--quiet", "--full")
	if r.code != exitRateLimit || r.stdout != "" {
		t.Fatalf("quiet rate limit: %d %q %q", r.code, r.stdout, r.stderr)
	}
	lines := strings.Split(strings.TrimSpace(r.stderr), "\n")
	if n := strings.Count(r.stderr, "error:"); n != 1 {
		t.Fatalf("error printed %d times:\n%s", n, r.stderr)
	}
	if _, err := time.Parse(time.RFC3339, strings.Fields(lines[0])[0]); err != nil {
		t.Fatalf("log line without a timestamp: %q", lines[0])
	}
	if n := e.fake.CountRequests("GET /v1/me/player/recently-played"); n != 2 {
		t.Fatalf("plays not synced before the rate-limited step: %d requests", n)
	}
	r = e.run("sync", "--quiet")
	if r.code != exitRateLimit || !strings.Contains(r.stderr, "not calling Spotify until") {
		t.Fatalf("back-off: %s", r.stderr)
	}
	if _, err := time.Parse(time.RFC3339, strings.Fields(r.stderr)[0]); err != nil {
		t.Fatalf("back-off line without a timestamp: %q", r.stderr)
	}
}

// The scheduled job keeps backing up while the login has expired; the
// steps are skipped stopped_after_error with no step to blame.
func TestSyncWithoutSpotifyLoginStillBacksUp(t *testing.T) {
	e := newCLI(t)
	e.login()
	e.seedLibrary()
	e.ok("sync", "--only", "library")
	e.ok("auth", "logout")
	r, ej := e.failJSON("sync", "--quiet", "--backup")
	var d syncDoc
	if r.code != exitAuth || ej.Code != contract.AuthRequired || !partialOf(ej, "sync", &d) || d.Backup == nil {
		t.Fatalf("logged-out sync: %d %s %s", r.code, r.stdout, r.stderr)
	}
	sk := stepOf(t, d, "plays").Skip
	if d.Outcome != "none" || len(d.Steps) != 4 || sk.Reason != "stopped_after_error" || *sk.Code != "auth_required" || sk.StoppedBy != nil {
		t.Fatalf("steps = %+v", d.Steps)
	}
	if b, _ := store.Backups(e.paths.BackupDir()); len(b) != 1 {
		t.Fatalf("backups: %v", b)
	}
	// No database and no client ID: every step is still listed.
	f := newCLI(t)
	r, ej = f.failJSON("sync")
	if r.code != exitAuth || ej.Code != contract.ConfigMissing || !partialOf(ej, "sync", &d) || len(d.Steps) != 4 || kindOf(d.Freshness, "top")["read_at"] != nil {
		t.Fatalf("unconfigured sync: %d %s", r.code, r.stderr)
	}
}

// A failed --backup is a warning; the synced data stands and sync exits 0.
func TestSyncBackupFailureIsAWarning(t *testing.T) {
	e := newCLI(t)
	e.login()
	e.seedLibrary()
	if err := os.MkdirAll(e.paths.DataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(e.paths.BackupDir(), []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	var d syncDoc
	e.docOK("sync", &d, "sync", "--backup")
	if d.Outcome != "complete" || d.Backup != nil || len(d.Warnings) != 1 || d.Warnings[0].Code != contract.BackupFailed || d.Warnings[0].Details["path"] == nil {
		t.Fatalf("sync with a failing backup = %+v", d.Warnings)
	}
}
