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

// DefaultAccount is the name of the first account: a first login creates
// it, and the files of spindle versions before accounts move into it.
const DefaultAccount = "default"

// AccountEnv selects the account when --account is not given.
const AccountEnv = "SPINDLE_ACCOUNT"

// Where an account selection came from, highest precedence first.
const (
	FromFlag     = "flag"     // --account
	FromEnv      = "env"      // SPINDLE_ACCOUNT
	FromSaved    = "saved"    // spindle account use
	FromSchedule = "schedule" // a scheduled run naming no account
	FromOnly     = "only"     // the one account there is
	FromFallback = "fallback" // no account yet: the first login creates default
)

// Selection is the account a command works on and why.
type Selection struct {
	Name   string `json:"name"`
	Source string `json:"source"`
}

// Explicit reports whether something chose the account, so commands meant
// to be repeated (fixes) must name it to reach the same one.
func (s Selection) Explicit() bool {
	return s.Source == FromFlag || s.Source == FromEnv || s.Source == FromSaved || s.Source == FromSchedule
}

var accountName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

// ValidAccountName checks that name can be a folder name on every OS and in
// a crontab line without quoting.
func ValidAccountName(name string) error {
	if accountName.MatchString(name) {
		return nil
	}
	return fmt.Errorf("account name %q must be 1 to 32 lowercase letters, digits, - or _, starting with a letter or digit", name)
}

// Account returns the paths of the named account, with p the root paths:
// every account lives in accounts/<name> under both directories.
func (p Paths) Account(name string) Paths {
	return Paths{
		ConfigDir: filepath.Join(p.ConfigDir, "accounts", name),
		DataDir:   filepath.Join(p.DataDir, "accounts", name),
	}
}

// AccountsFile records the account spindle account use chose, and the one
// scheduled runs that name no account use. It lives in the root config
// directory.
func (p Paths) AccountsFile() string { return filepath.Join(p.ConfigDir, "account.json") }

// Accounts is account.json.
type Accounts struct {
	// Current is the account spindle account use saved.
	Current string `json:"account,omitempty"`
	// Schedule is the account a quiet sync or tick that names no account
	// uses: jobs installed before accounts existed run that way. Moving the
	// old layout sets it.
	Schedule string `json:"schedule_account,omitempty"`
}

// LoadAccounts reads account.json; a missing file is empty.
func LoadAccounts(base Paths) (Accounts, error) {
	var a Accounts
	data, err := os.ReadFile(base.AccountsFile())
	if errors.Is(err, fs.ErrNotExist) {
		return a, nil
	}
	if err != nil {
		return a, err
	}
	if err := json.Unmarshal(data, &a); err != nil {
		return a, fmt.Errorf("reading %s: %w", base.AccountsFile(), err)
	}
	for _, n := range []string{a.Current, a.Schedule} {
		if n != "" {
			if err := ValidAccountName(n); err != nil {
				return a, fmt.Errorf("%s: %w", base.AccountsFile(), err)
			}
		}
	}
	return a, nil
}

// SaveAccounts writes account.json, or removes it when a is empty.
func SaveAccounts(base Paths, a Accounts) error {
	if a == (Accounts{}) {
		err := os.Remove(base.AccountsFile())
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	data, err := json.MarshalIndent(a, "", "  ")
	if err != nil {
		return err
	}
	return fsutil.WriteFileAtomic(base.AccountsFile(), append(data, '\n'), 0o600)
}

// AmbiguousAccountError means several accounts exist and nothing chose one.
type AmbiguousAccountError struct {
	Names []string
}

func (e *AmbiguousAccountError) Error() string {
	return fmt.Sprintf("%d accounts exist (%s) and nothing chose one", len(e.Names), strings.Join(e.Names, ", "))
}

// SelectAccount picks the account: the flag (when set), then env, then for
// a scheduled run (quiet) the schedule account, else the saved account;
// then the only account there is, or default when there is none. With
// several accounts and nothing choosing it returns *AmbiguousAccountError.
func SelectAccount(base Paths, flag string, flagSet bool, env string, quiet bool) (Selection, error) {
	pick := func(name, source string) (Selection, error) {
		if err := ValidAccountName(name); err != nil {
			return Selection{}, err
		}
		return Selection{Name: name, Source: source}, nil
	}
	if flagSet {
		return pick(flag, FromFlag)
	}
	if env = strings.TrimSpace(env); env != "" {
		return pick(env, FromEnv)
	}
	saved, err := LoadAccounts(base)
	if err != nil {
		return Selection{}, err
	}
	switch {
	case quiet && saved.Schedule != "":
		return Selection{Name: saved.Schedule, Source: FromSchedule}, nil
	case !quiet && saved.Current != "":
		return Selection{Name: saved.Current, Source: FromSaved}, nil
	}
	names, err := ListAccounts(base)
	if err != nil {
		return Selection{}, err
	}
	switch len(names) {
	case 0:
		return Selection{Name: DefaultAccount, Source: FromFallback}, nil
	case 1:
		return Selection{Name: names[0], Source: FromOnly}, nil
	}
	return Selection{}, &AmbiguousAccountError{Names: names}
}

// ListAccounts returns every account that has a config or data folder, by
// name.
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
			if e.IsDir() && ValidAccountName(e.Name()) == nil && !slices.Contains(names, e.Name()) {
				names = append(names, e.Name())
			}
		}
	}
	slices.Sort(names)
	return names, nil
}

// AccountExists reports whether the account has a config or data folder.
func AccountExists(base Paths, name string) bool {
	p := base.Account(name)
	for _, dir := range []string{p.ConfigDir, p.DataDir} {
		if fi, err := os.Stat(dir); err == nil && fi.IsDir() {
			return true
		}
	}
	return false
}
