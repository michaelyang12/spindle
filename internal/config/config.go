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

// Paths locates spindle's files. Config lives under $XDG_CONFIG_HOME/spindle
// (default ~/.config/spindle) and data under $XDG_DATA_HOME/spindle (default
// ~/.local/share/spindle) on every OS, macOS included.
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
func (p Paths) TokenLock() string  { return p.TokenFile() + ".lock" }
func (p Paths) DBFile() string     { return filepath.Join(p.DataDir, "spindle.db") }
func (p Paths) BackupDir() string  { return filepath.Join(p.DataDir, "backups") }
func (p Paths) SyncLock() string   { return filepath.Join(p.DataDir, "sync.lock") }
func (p Paths) LogFile() string    { return filepath.Join(p.DataDir, "sync.log") }

type Config struct {
	ClientID     string `json:"client_id,omitempty"`
	RedirectPort int    `json:"redirect_port,omitempty"`
}

// Key describes one setting.
type Key struct {
	Name string
	Env  string
	Help string
	// Type is the JSON type of the key's value: string or integer.
	Type string
	// Default is the value used when neither the environment nor
	// config.json sets the key; nil when there is none.
	Default any
	// Secret keys never have their value printed (Entry.Redacted).
	Secret bool
}

var Keys = []Key{
	{Name: "client_id", Env: "SPINDLE_CLIENT_ID", Help: "Client ID of your Spotify developer app", Type: "string"},
	{Name: "redirect_port", Env: "SPINDLE_REDIRECT_PORT", Help: fmt.Sprintf("Port for the login callback http://127.0.0.1:<port>/callback (default %d)", DefaultRedirectPort),
		Type: "integer", Default: DefaultRedirectPort},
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
		return c, &InvalidError{Source: "file", Name: p.ConfigFile(), Err: err}
	}
	return c, nil
}

// InvalidError is a config file that cannot be read as JSON, or an
// environment override with a bad value.
type InvalidError struct {
	Source string // file or env
	Name   string // the file's path or the variable's name
	Value  string // the variable's value; "" for a file
	Err    error
}

func (e *InvalidError) Error() string {
	if e.Source == "file" {
		return fmt.Sprintf("reading %s: %v", e.Name, e.Err)
	}
	return fmt.Sprintf("%s: %v", e.Name, e.Err)
}

func (e *InvalidError) Unwrap() error { return e.Err }

// Load reads config.json and applies SPINDLE_* environment overrides.
func Load(p Paths) (Config, error) {
	c, err := LoadFile(p)
	if err != nil {
		return c, err
	}
	for _, k := range Keys {
		if v, ok := os.LookupEnv(k.Env); ok && v != "" {
			if err := c.Set(k.Name, v); err != nil {
				return c, &InvalidError{Source: "env", Name: k.Env, Value: v, Err: err}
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
