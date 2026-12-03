package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/michaelyang12/spindle/internal/config"
	"github.com/michaelyang12/spindle/internal/contract"
	"github.com/michaelyang12/spindle/internal/fakespotify"
	"github.com/michaelyang12/spindle/internal/spotify"
	"github.com/michaelyang12/spindle/schemas/schematest"
)

// configKey decodes a ConfigKey in tests; numbers come back as float64, so
// values are compared as text.
type configKey struct {
	Key       string  `json:"key"`
	Value     any     `json:"value"`
	Source    *string `json:"source"`
	FileValue any     `json:"file_value"`
	Default   any     `json:"default"`
	Secret    bool    `json:"secret"`
	Redacted  bool    `json:"redacted"`
}

func (k configKey) String() string {
	src := "null"
	if k.Source != nil {
		src = *k.Source
	}
	return fmt.Sprintf("%s=%v (source %s, file %v, default %v, redacted %v)", k.Key, k.Value, src, k.FileValue, k.Default, k.Redacted)
}

type configChangeDoc struct {
	Op                string    `json:"op"`
	Key               string    `json:"key"`
	Changed           bool      `json:"changed"`
	PreviousFileValue any       `json:"previous_file_value"`
	Entry             configKey `json:"entry"`
	ConfigFile        string    `json:"config_file"`
}

func TestConfigDocument(t *testing.T) {
	e := newCLI(t)
	var doc struct {
		Keys  map[string]configKey `json:"keys"`
		Paths map[string]string    `json:"paths"`
	}
	e.docOK("config", &doc, "config")
	if k := doc.Keys["client_id"]; k.Source != nil || k.Value != nil || k.FileValue != nil {
		t.Errorf("unset client_id: %v", k)
	}
	if k := doc.Keys["redirect_port"]; k.String() != "redirect_port=8765 (source default, file <nil>, default 8765, redacted false)" {
		t.Errorf("default redirect_port: %v", k)
	}
	if doc.Paths["token_lock"] != e.paths.TokenFile()+".lock" || doc.Paths["sync_log"] != e.paths.LogFile() || len(doc.Paths) != 7 {
		t.Errorf("paths = %v", doc.Paths)
	}

	var ch configChangeDoc
	e.docOK("config.change", &ch, "config", "set", "client_id", "abc123")
	if !ch.Changed || ch.Op != "set" || ch.PreviousFileValue != nil || ch.Entry.String() != "client_id=abc123 (source file, file abc123, default <nil>, redacted false)" {
		t.Errorf("set client_id: %+v", ch)
	}
	e.docOK("config.change", &ch, "config", "set", "client_id", "abc123")
	if ch.Changed || ch.PreviousFileValue != "abc123" {
		t.Errorf("set the same value again: %+v", ch)
	}

	t.Setenv("SPINDLE_CLIENT_ID", "fromenv")
	e.docOK("config", &doc, "config")
	if k := doc.Keys["client_id"]; k.String() != "client_id=fromenv (source env, file abc123, default <nil>, redacted false)" {
		t.Errorf("env override: %v", k)
	}
	if out := e.ok("config"); !strings.Contains(out, "fromenv") || !strings.Contains(out, "env SPINDLE_CLIENT_ID") {
		t.Errorf("text config:\n%s", out)
	}
	e.docOK("config.change", &ch, "config", "set", "client_id", "other")
	if !ch.Changed || ch.PreviousFileValue != "abc123" || *ch.Entry.Source != "env" || ch.Entry.FileValue != "other" {
		t.Errorf("set under an env override: %+v", ch)
	}
	if out := e.ok("config", "set", "client_id", "third"); !strings.Contains(out, "SPINDLE_CLIENT_ID is set in the environment") {
		t.Errorf("text set under an env override:\n%s", out)
	}

	e.docOK("config.change", &ch, "config", "set", "redirect_port", "9000")
	if ch.Entry.String() != "redirect_port=9000 (source file, file 9000, default 8765, redacted false)" {
		t.Errorf("set redirect_port: %+v", ch)
	}
	e.docOK("config.change", &ch, "config", "unset", "redirect_port")
	if !ch.Changed || ch.Op != "unset" || fmt.Sprint(ch.PreviousFileValue) != "9000" || *ch.Entry.Source != "default" {
		t.Errorf("unset redirect_port: %+v", ch)
	}
	e.docOK("config.change", &ch, "config", "unset", "redirect_port")
	if ch.Changed || ch.PreviousFileValue != nil {
		t.Errorf("unset an unset key: %+v", ch)
	}
	if cfg, _ := config.LoadFile(e.paths); cfg.RedirectPort != 0 || cfg.ClientID != "third" {
		t.Errorf("config.json = %+v", cfg)
	}
}

func TestConfigChangeLeavesFileAlone(t *testing.T) {
	e := newCLI(t)
	var ch configChangeDoc
	e.docOK("config.change", &ch, "config", "unset", "client_id")
	if ch.Changed || ch.ConfigFile != e.paths.ConfigFile() {
		t.Errorf("unset with no config file: %+v", ch)
	}
	if _, err := os.Stat(e.paths.ConfigFile()); !os.IsNotExist(err) {
		t.Errorf("unset of an unset key created config.json: %v", err)
	}
}

func TestConfigRefusesBadKeys(t *testing.T) {
	e := newCLI(t)
	r := e.fail("config", "set", "nope", "x")
	if !strings.Contains(r.stderr, "unknown config key") || !strings.Contains(r.stderr, "fix: spindle config set --help") || r.code != exitUsage {
		t.Fatalf("stderr = %s", r.stderr)
	}
	r, ej := e.failJSON("config", "set", "redirect_port", "http")
	if r.code != exitUsage || !strings.Contains(ej.Message, "port number") {
		t.Fatalf("bad port: %s", r.stderr)
	}
	if r := e.fail("config", "set", "lastfm_api_key", "x"); r.code != exitUsage {
		t.Fatalf("removed key accepted: %d %s", r.code, r.stderr)
	}
	t.Setenv("SPINDLE_REDIRECT_PORT", "http")
	if r, ej := e.failJSON("config"); r.code != exitAuth || ej.Code != "config_invalid" || ej.Details["name"] != "SPINDLE_REDIRECT_PORT" {
		t.Fatalf("bad env value: %s", r.stderr)
	}
}

// TestConfigRedactsSecrets marks client_id secret for the test: its value
// must never reach any output.
func TestConfigRedactsSecrets(t *testing.T) {
	keys := slices.Clone(config.Keys)
	t.Cleanup(func() { config.Keys = keys })
	config.Keys = slices.Clone(keys)
	config.Keys[0].Secret = true
	e := newCLI(t)
	const secret = "s3cret-value"
	var ch configChangeDoc
	e.docOK("config.change", &ch, "config", "set", "client_id", secret)
	if !ch.Entry.Redacted || ch.Entry.Value != nil || ch.Entry.FileValue != nil || !ch.Entry.Secret {
		t.Errorf("set secret: %+v", ch)
	}
	e.docOK("config.change", &ch, "config", "set", "client_id", "s3cret-two")
	if ch.PreviousFileValue != nil {
		t.Errorf("previous value of a secret printed: %+v", ch)
	}
	var doc struct {
		Keys map[string]configKey `json:"keys"`
	}
	e.docOK("config", &doc, "config")
	if k := doc.Keys["client_id"]; !k.Redacted || k.Value != nil || *k.Source != "file" {
		t.Errorf("secret in config: %v", k)
	}
	t.Setenv("SPINDLE_CLIENT_ID", "env-secret")
	for _, args := range [][]string{{"config"}, {"config", "--json"}, {"config", "set", "client_id", secret, "--json"},
		{"config", "unset", "client_id", "--json"}, {"config", "set", "client_id", secret}} {
		out := e.ok(args...)
		if strings.Contains(out, "s3cret") || strings.Contains(out, "env-secret") {
			t.Errorf("spindle %s printed a secret:\n%s", strings.Join(args, " "), out)
		}
	}
	if out := e.ok("config"); !strings.Contains(out, "(redacted)") {
		t.Errorf("text config should mark the secret redacted:\n%s", out)
	}
	e.docOK("config.change", &ch, "config", "unset", "client_id")
	if !ch.Entry.Redacted || *ch.Entry.Source != "env" {
		t.Errorf("secret still set in the environment: %+v", ch)
	}
}

// authDocT decodes urn:spindle:auth.status:2 data in tests.
type authDocT struct {
	LoggedIn             bool     `json:"logged_in"`
	TokenFile            string   `json:"token_file"`
	Scopes               []string `json:"scopes"`
	MissingScopes        []string `json:"missing_scopes"`
	AccessTokenExpiresAt *string  `json:"access_token_expires_at"`
	Refreshable          bool     `json:"refreshable"`
	Account              struct {
		Status      string  `json:"status"`
		SkipReason  *string `json:"skip_reason"`
		UserID      *string `json:"user_id"`
		DisplayName *string `json:"display_name"`
		Error       *struct {
			Code     string `json:"code"`
			ExitCode int    `json:"exit_code"`
		} `json:"error"`
	} `json:"account"`
}

func TestAuthLoginStatusLogout(t *testing.T) {
	e := newCLI(t)
	var st authDocT
	e.docOK("auth.status", &st, "auth", "status")
	if st.LoggedIn || st.Account.Status != "skipped" || *st.Account.SkipReason != "not_logged_in" ||
		!slices.Equal(st.MissingScopes, spotify.Scopes) || st.TokenFile != e.paths.TokenFile() {
		t.Fatalf("status before login: %+v", st)
	}
	if out := e.ok("auth", "status"); !strings.Contains(out, "spindle auth login") {
		t.Errorf("text status before login:\n%s", out)
	}
	if len(e.fake.RequestLog()) != 0 {
		t.Error("status without a login called Spotify")
	}

	e.ok("config", "set", "client_id", "test-client")
	port := freePort(t)
	r := e.run("auth", "login", "--port", strconv.Itoa(port))
	if r.code != 0 {
		t.Fatalf("login failed: %s", r.stderr)
	}
	if !strings.Contains(r.stdout, "Spindle Tester (spindletester)") || !strings.Contains(r.stderr, "127.0.0.1:"+strconv.Itoa(port)+"/callback") {
		t.Fatalf("login output:\n%s\n%s", r.stdout, r.stderr)
	}
	tok, err := spotify.LoadToken(e.paths.TokenFile())
	if err != nil || tok.AccessToken != "access-login" {
		t.Fatalf("token = %+v, %v", tok, err)
	}
	e.docOK("auth.status", &st, "auth", "status")
	if !st.LoggedIn || st.Account.Status != "ok" || *st.Account.UserID != fakespotify.MeID || *st.Account.DisplayName != "Spindle Tester" ||
		len(st.MissingScopes) != 0 || !st.Refreshable || st.AccessTokenExpiresAt == nil || !slices.IsSorted(st.Scopes) {
		t.Fatalf("status = %+v", st)
	}

	var lo struct {
		Removed   bool   `json:"removed"`
		TokenFile string `json:"token_file"`
	}
	e.docOK("auth.logout", &lo, "auth", "logout")
	if !lo.Removed || lo.TokenFile != e.paths.TokenFile() {
		t.Fatalf("logout = %+v", lo)
	}
	e.docOK("auth.logout", &lo, "auth", "logout")
	if lo.Removed {
		t.Fatalf("logout without a token = %+v", lo)
	}
	e.docOK("auth.status", &st, "auth", "status")
	if st.LoggedIn || st.Account.Status != "skipped" {
		t.Fatalf("status after logout: %+v", st)
	}
}

// loginDoc runs auth login --json and decodes its document. Unlike docOK
// it allows stderr: the login URL and the wait for the callback are prose
// for the person, which the contract allows there on exit 0 (but no JSON).
func (e *cliEnv) loginDoc(v *authDocT) {
	e.t.Helper()
	args := []string{"auth", "login", "--port", strconv.Itoa(freePort(e.t)), "--json"}
	r := e.run(args...)
	if r.code != 0 {
		e.t.Fatalf("auth login: exit %d\n%s", r.code, r.stderr)
	}
	if strings.Contains(r.stderr, "{") || !strings.Contains(r.stderr, "/callback") {
		e.t.Errorf("auth login --json stderr:\n%s", r.stderr)
	}
	if err := schematest.Validate("auth.status", []byte(r.stdout)); err != nil {
		e.t.Fatalf("auth login --json does not match auth.status: %v\n%s", err, r.stdout)
	}
	var doc struct {
		Data authDocT `json:"data"`
	}
	if err := json.Unmarshal([]byte(r.stdout), &doc); err != nil {
		e.t.Fatal(err)
	}
	*v = doc.Data
}

// TestAuthLoginDocument: auth login reports the auth status document.
func TestAuthLoginDocument(t *testing.T) {
	e := newCLI(t)
	e.ok("config", "set", "client_id", "test-client")
	var st authDocT
	e.loginDoc(&st)
	if !st.LoggedIn || st.Account.Status != "ok" || *st.Account.UserID != fakespotify.MeID {
		t.Fatalf("login document = %+v", st)
	}
}

// TestAuthStatusReportsAccountFailures: a refused or revoked login exits 0
// with the failure in account.error, and the token's own facts still shown.
func TestAuthStatusReportsAccountFailures(t *testing.T) {
	e := newCLI(t)
	e.login()
	e.fake.Queue("GET", "/v1/me", fakespotify.Response{Status: 403, Body: string(fakespotify.Fixture("error_403_playlist.json"))})
	var st authDocT
	e.docOK("auth.status", &st, "auth", "status")
	if st.Account.Status != "error" || st.Account.Error.Code != "forbidden" || st.Account.Error.ExitCode != exitAuth || !st.LoggedIn {
		t.Fatalf("403: %+v", st)
	}

	tok := &spotify.Token{AccessToken: "stale", RefreshToken: "revoked", Scope: "user-top-read", ExpiresAt: time.Now().Add(-time.Hour)}
	if err := spotify.SaveToken(e.paths.TokenFile(), tok); err != nil {
		t.Fatal(err)
	}
	e.docOK("auth.status", &st, "auth", "status")
	if st.Account.Status != "error" || st.Account.Error.Code != "auth_required" || st.Account.UserID != nil ||
		len(st.MissingScopes) != len(spotify.Scopes)-1 || slices.Contains(st.MissingScopes, "user-top-read") {
		t.Fatalf("revoked login: %+v", st)
	}
	if out := e.ok("auth", "status"); !strings.Contains(out, "fix: spindle auth login") {
		t.Errorf("text status of a revoked login:\n%s", out)
	}

	e.login()
	if err := os.Remove(e.paths.ConfigFile()); err != nil {
		t.Fatal(err)
	}
	e.docOK("auth.status", &st, "auth", "status")
	if st.Account.Status != "error" || st.Account.Error.Code != "config_missing" {
		t.Fatalf("no client ID: %+v", st)
	}
}

// TestAuthStatusBackOff: a 429 on /me fails the command and is recorded;
// the next status refuses before calling Spotify unless --force.
func TestAuthStatusBackOff(t *testing.T) {
	e := newCLI(t)
	e.login()
	e.seedLibrary()
	e.ok("sync")
	e.fake.Queue("GET", "/v1/me", fakespotify.Response{Status: 429, Body: rateLimit429, Header: map[string]string{"Retry-After": "7200"}})
	r, ej := e.failJSON("auth", "status")
	if r.code != exitRateLimit || ej.Code != "rate_limited" {
		t.Fatalf("429 on /me: %s", r.stderr)
	}
	before := len(e.fake.RequestLog())
	r, ej = e.failJSON("auth", "status")
	if r.code != exitRateLimit || ej.Code != "backed_off" || len(e.fake.RequestLog()) != before {
		t.Fatalf("status during the back-off: %s", r.stderr)
	}
	if !slices.ContainsFunc(ej.Actions, func(a contract.Action) bool { return a.Kind == "override" && slices.Contains(a.Argv, "--force") }) {
		t.Errorf("back-off offers no --force override: %+v", ej.Actions)
	}
	var st authDocT
	e.docOK("auth.status", &st, "auth", "status", "--force")
	if st.Account.Status != "ok" {
		t.Fatalf("forced status: %+v", st)
	}
	// The forced call's answer ended the back-off.
	e.docOK("auth.status", &st, "auth", "status")
}

func TestLoginKeepsTokenWhenAccountCheckFails(t *testing.T) {
	e := newCLI(t)
	e.ok("config", "set", "client_id", "test-client")
	e.fake.Queue("GET", "/v1/me", fakespotify.Response{Status: 403, Body: string(fakespotify.Fixture("error_403_playlist.json"))})
	var st authDocT
	e.loginDoc(&st)
	if !st.LoggedIn || st.Account.Status != "error" || st.Account.Error.Code != "forbidden" {
		t.Fatalf("login with a refused account: %+v", st)
	}
	if _, err := spotify.LoadToken(e.paths.TokenFile()); err != nil {
		t.Fatal("token not saved")
	}
}
