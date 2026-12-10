package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/michaelyang12/spindle/internal/fsutil"
)

// DefaultAccount is the account whose files live directly in the config and
// data directories, where they were before spindle had accounts.
const DefaultAccount = "default"

// AccountEnv selects the account when --account is not given.
const AccountEnv = "SPINDLE_ACCOUNT"

// Where an account selection came from, highest precedence first.
const (
	FromFlag     = "flag"     // --account
	FromEnv      = "env"      // SPINDLE_ACCOUNT
	FromSaved    = "saved"    // spindle account use
	FromFallback = "fallback" // nothing chose one: the default account
)

// Selection is the account a command works on and why.
type Selection struct {
	Name   string `json:"name"`
	Source string `json:"source"`
}

// Explicit reports whether something chose the account, so commands meant
// to be repeated (fixes, scheduled runs) must name it to reach the same one.
func (s Selection) Explicit() bool { return s.Source != FromFallback && s.Source != "" }

var accountName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

// ValidAccountName checks that name can be a folder name on every OS and in
// a crontab line without quoting.
func ValidAccountName(name string) error {
	if accountName.MatchString(name) {
		return nil
	}
	return fmt.Errorf("account name %q must be 1 to 32 lowercase letters, digits, - or _, starting with a letter or digit", name)
}

// Account returns the paths of the named account, with p the default
// account's paths. Other accounts live in accounts/<name> under both.
func (p Paths) Account(name string) Paths {
	if name == DefaultAccount || name == "" {
		return p
	}
	return Paths{
		ConfigDir: filepath.Join(p.ConfigDir, "accounts", name),
		DataDir:   filepath.Join(p.DataDir, "accounts", name),
	}
}

// CurrentFile records the account spindle account use chose. It lives in the
// default account's config directory.
func (p Paths) CurrentFile() string { return filepath.Join(p.ConfigDir, "account.json") }

type current struct {
	Account string `json:"account"`
}

// LoadCurrent reads the saved account, or "" when none is saved.
func LoadCurrent(base Paths) (string, error) {
	data, err := os.ReadFile(base.CurrentFile())
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var c current
	if err := json.Unmarshal(data, &c); err != nil {
		return "", fmt.Errorf("reading %s: %w", base.CurrentFile(), err)
	}
	if c.Account == "" {
		return "", nil
	}
	if err := ValidAccountName(c.Account); err != nil {
		return "", fmt.Errorf("%s: %w", base.CurrentFile(), err)
	}
	return c.Account, nil
}

// SaveCurrent saves the account commands use when neither --account nor
// SPINDLE_ACCOUNT names one. Saving the default account removes the file.
func SaveCurrent(base Paths, name string) error {
	if name == DefaultAccount {
		err := os.Remove(base.CurrentFile())
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	data, err := json.MarshalIndent(current{Account: name}, "", "  ")
	if err != nil {
		return err
	}
	return fsutil.WriteFileAtomic(base.CurrentFile(), append(data, '\n'), 0o600)
}

// SelectAccount picks the account: flag (when set), then env, then the
// saved account (unless useSaved is false), then the default account.
func SelectAccount(base Paths, flag string, flagSet bool, env string, useSaved bool) (Selection, error) {
	pick := func(name, source string) (Selection, error) {
		if err := ValidAccountName(name); err != nil {
			return Selection{}, err
		}
		return Selection{Name: name, Source: source}, nil
	}
	switch {
	case flagSet:
		return pick(flag, FromFlag)
	case strings.TrimSpace(env) != "":
		return pick(strings.TrimSpace(env), FromEnv)
	case useSaved:
		saved, err := LoadCurrent(base)
		if err != nil {
			return Selection{}, err
		}
		if saved != "" {
			return Selection{Name: saved, Source: FromSaved}, nil
		}
	}
	return Selection{Name: DefaultAccount, Source: FromFallback}, nil
}

// ListAccounts returns the default account, then every other account that
// has a config or data folder, by name.
func ListAccounts(base Paths) ([]string, error) {
	var names []string
	for _, dir := range []string{base.ConfigDir, base.DataDir} {
		entries, err := os.ReadDir(filepath.Join(dir, "accounts"))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			if e.IsDir() && ValidAccountName(e.Name()) == nil && e.Name() != DefaultAccount && !slices.Contains(names, e.Name()) {
				names = append(names, e.Name())
			}
		}
	}
	slices.Sort(names)
	return append([]string{DefaultAccount}, names...), nil
}

// AccountExists reports whether the account has a config or data folder.
// The default account always exists.
func AccountExists(base Paths, name string) bool {
	if name == DefaultAccount {
		return true
	}
	p := base.Account(name)
	for _, dir := range []string{p.ConfigDir, p.DataDir} {
		if fi, err := os.Stat(dir); err == nil && fi.IsDir() {
			return true
		}
	}
	return false
}
