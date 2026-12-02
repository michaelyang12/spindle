package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDefaultPathsHonourXDG(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", "/cfg")
	t.Setenv("XDG_DATA_HOME", "/data")
	p, err := DefaultPaths()
	if err != nil {
		t.Fatal(err)
	}
	if p.ConfigFile() != "/cfg/spindle/config.json" || p.DBFile() != "/data/spindle/spindle.db" || p.TokenFile() != "/cfg/spindle/token.json" {
		t.Fatalf("paths = %+v", p)
	}
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("XDG_DATA_HOME", "")
	home, _ := os.UserHomeDir()
	p, _ = DefaultPaths()
	if p.ConfigDir != filepath.Join(home, ".config", "spindle") || p.DataDir != filepath.Join(home, ".local", "share", "spindle") {
		t.Fatalf("defaults = %+v", p)
	}
}

func TestSaveLoadAndEnv(t *testing.T) {
	p := Paths{ConfigDir: t.TempDir()}
	c := Config{ClientID: "id", RedirectPort: 9000}
	if err := Save(p, c); err != nil {
		t.Fatal(err)
	}
	info, _ := os.Stat(p.ConfigFile())
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("perm = %v", info.Mode().Perm())
	}
	t.Setenv("SPINDLE_LASTFM_API_KEY", "envkey")
	got, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if got.ClientID != "id" || got.LastfmAPIKey != "envkey" || got.Port() != 9000 {
		t.Fatalf("config = %+v", got)
	}
	t.Setenv("SPINDLE_REDIRECT_PORT", "abc")
	if _, err := Load(p); err == nil {
		t.Fatal("bad env port accepted")
	}
}
