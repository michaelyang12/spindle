package cli

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/michaelyang12/spindle/internal/config"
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
