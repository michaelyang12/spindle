package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/michaelyang12/spindle/internal/fsutil"
)

const DefaultRedirectPort = 8765

// Paths locates spindle's files. The root paths are $XDG_CONFIG_HOME/spindle
// (default ~/.config/spindle) and $XDG_DATA_HOME/spindle (default
// ~/.local/share/spindle) on every OS, macOS included; they hold what all
// accounts share (config.json, account.json). Paths.Account gives an
// account's own, where its login, database and the rest live.
type Paths struct {
	ConfigDir string
	DataDir   string
}

func DefaultPaths() (Paths, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return Paths{}, err
	}
	cfg := os.Getenv("XDG_CONFIG_HOME")
	if cfg == "" {
		cfg = filepath.Join(home, ".config")
	}
	data := os.Getenv("XDG_DATA_HOME")
	if data == "" {
		data = filepath.Join(home, ".local", "share")
	}
	return Paths{ConfigDir: filepath.Join(cfg, "spindle"), DataDir: filepath.Join(data, "spindle")}, nil
}

func (p Paths) ConfigFile() string { return filepath.Join(p.ConfigDir, "config.json") }
func (p Paths) TokenFile() string  { return filepath.Join(p.ConfigDir, "token.json") }
func (p Paths) DBFile() string     { return filepath.Join(p.DataDir, "spindle.db") }
func (p Paths) BackupDir() string  { return filepath.Join(p.DataDir, "backups") }
func (p Paths) SyncLock() string   { return filepath.Join(p.DataDir, "sync.lock") }
func (p Paths) LogFile() string    { return filepath.Join(p.DataDir, "sync.log") }

type Config struct {
	ClientID     string `json:"client_id,omitempty"`
	RedirectPort int    `json:"redirect_port,omitempty"`
}

type Key struct {
	Name string
	Env  string
	Help string
}

var Keys = []Key{
	{Name: "client_id", Env: "SPINDLE_CLIENT_ID", Help: "Client ID of your Spotify developer app"},
	{Name: "redirect_port", Env: "SPINDLE_REDIRECT_PORT", Help: fmt.Sprintf("Port for the login callback http://127.0.0.1:<port>/callback (default %d)", DefaultRedirectPort)},
}

func LookupKey(name string) (Key, bool) {
	i := slices.IndexFunc(Keys, func(k Key) bool { return k.Name == name })
	if i < 0 {
		return Key{}, false
	}
	return Keys[i], true
}

func KeyNames() []string {
	names := make([]string, len(Keys))
	for i, k := range Keys {
		names[i] = k.Name
	}
	return names
}

// LoadFile reads config.json only. A missing file is an empty config.
func LoadFile(p Paths) (Config, error) {
	var c Config
	data, err := os.ReadFile(p.ConfigFile())
	if errors.Is(err, fs.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return c, err
	}
	if err := json.Unmarshal(data, &c); err != nil {
		return c, fmt.Errorf("reading %s: %w", p.ConfigFile(), err)
	}
	return c, nil
}

// Load reads config.json and applies SPINDLE_* environment overrides.
func Load(p Paths) (Config, error) {
	c, err := LoadFile(p)
	if err != nil {
		return c, err
	}
	return ApplyEnv(c)
}

// Inherit fills the keys c leaves unset from base (the shared config.json
// in the root), and returns the names of the keys it filled.
func (c Config) Inherit(base Config) (Config, []string) {
	var filled []string
	if c.ClientID == "" && base.ClientID != "" {
		c.ClientID = base.ClientID
		filled = append(filled, "client_id")
	}
	if c.RedirectPort == 0 && base.RedirectPort != 0 {
		c.RedirectPort = base.RedirectPort
		filled = append(filled, "redirect_port")
	}
	return c, filled
}

// ApplyEnv applies SPINDLE_* environment overrides to c.
func ApplyEnv(c Config) (Config, error) {
	for _, k := range Keys {
		if v, ok := os.LookupEnv(k.Env); ok && v != "" {
			if err := c.Set(k.Name, v); err != nil {
				return c, fmt.Errorf("%s: %w", k.Env, err)
			}
		}
	}
	return c, nil
}

func Save(p Paths, c Config) error {
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return fsutil.WriteFileAtomic(p.ConfigFile(), append(data, '\n'), 0o600)
}

func (c Config) Port() int {
	if c.RedirectPort == 0 {
		return DefaultRedirectPort
	}
	return c.RedirectPort
}

func (c Config) Get(name string) (string, error) {
	switch name {
	case "client_id":
		return c.ClientID, nil
	case "redirect_port":
		if c.RedirectPort == 0 {
			return "", nil
		}
		return strconv.Itoa(c.RedirectPort), nil
	}
	return "", unknownKey(name)
}

func (c *Config) Set(name, value string) error {
	value = strings.TrimSpace(value)
	switch name {
	case "client_id":
		c.ClientID = value
	case "redirect_port":
		if value == "" {
			c.RedirectPort = 0
			return nil
		}
		n, err := strconv.Atoi(value)
		if err != nil || n < 1 || n > 65535 {
			return fmt.Errorf("redirect_port must be a port number, got %q", value)
		}
		c.RedirectPort = n
	default:
		return unknownKey(name)
	}
	return nil
}

func unknownKey(name string) error {
	return fmt.Errorf("unknown config key %q (keys: %s)", name, strings.Join(KeyNames(), ", "))
}
