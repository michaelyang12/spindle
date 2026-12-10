package config

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestAccountPaths(t *testing.T) {
	base := Paths{ConfigDir: "/cfg/spindle", DataDir: "/data/spindle"}
	for _, name := range []string{DefaultAccount, "sam"} {
		p := base.Account(name)
		if p.TokenFile() != "/cfg/spindle/accounts/"+name+"/token.json" || p.DBFile() != "/data/spindle/accounts/"+name+"/spindle.db" ||
			p.LogFile() != "/data/spindle/accounts/"+name+"/sync.log" || p.SyncLock() != "/data/spindle/accounts/"+name+"/sync.lock" ||
			p.ConfigFile() != "/cfg/spindle/accounts/"+name+"/config.json" {
			t.Fatalf("account %s paths = %+v", name, p)
		}
	}
	if base.ConfigFile() != "/cfg/spindle/config.json" || base.AccountsFile() != "/cfg/spindle/account.json" {
		t.Fatalf("shared files: %s %s", base.ConfigFile(), base.AccountsFile())
	}
}

func TestValidAccountName(t *testing.T) {
	for _, ok := range []string{"default", "sam", "a", "partner-2", "x_y"} {
		if err := ValidAccountName(ok); err != nil {
			t.Errorf("%q refused: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "Sam", "../x", "a b", "-x", "a/b", "a.b", "abcdefghijklmnopqrstuvwxyz0123456"} {
		if ValidAccountName(bad) == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func mkAccount(t *testing.T, base Paths, name string) {
	t.Helper()
	if err := os.MkdirAll(base.Account(name).DataDir, 0o700); err != nil {
		t.Fatal(err)
	}
}

func TestSelectAccountPrecedence(t *testing.T) {
	base := Paths{ConfigDir: t.TempDir(), DataDir: t.TempDir()}
	sel := func(flag string, flagSet bool, env string, quiet bool) Selection {
		t.Helper()
		s, err := SelectAccount(base, flag, flagSet, env, quiet)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	// No account yet: the first login creates default.
	if s := sel("", false, "", false); s != (Selection{DefaultAccount, FromFallback}) || s.Explicit() {
		t.Fatalf("no accounts = %+v", s)
	}
	// One account, whatever its name, is the one.
	mkAccount(t, base, "michael")
	if s := sel("", false, "", false); s != (Selection{"michael", FromOnly}) || s.Explicit() {
		t.Fatalf("one account = %+v", s)
	}
	// Several, nothing choosing: refused, naming them.
	mkAccount(t, base, "sam")
	_, err := SelectAccount(base, "", false, "", false)
	var amb *AmbiguousAccountError
	if !errors.As(err, &amb) || !slices.Equal(amb.Names, []string{"michael", "sam"}) {
		t.Fatalf("several accounts: %v", err)
	}
	if err := SaveAccounts(base, Accounts{Current: "sam", Schedule: "michael"}); err != nil {
		t.Fatal(err)
	}
	if s := sel("", false, "", false); s != (Selection{"sam", FromSaved}) || !s.Explicit() {
		t.Fatalf("saved = %+v", s)
	}
	// A scheduled run naming no account uses the schedule account.
	if s := sel("", false, "", true); s != (Selection{"michael", FromSchedule}) {
		t.Fatalf("quiet = %+v", s)
	}
	if s := sel("", false, "env", true); s != (Selection{"env", FromEnv}) {
		t.Fatalf("env = %+v", s)
	}
	if s := sel("flag", true, "env", false); s != (Selection{"flag", FromFlag}) {
		t.Fatalf("flag = %+v", s)
	}
	if _, err := SelectAccount(base, "Bad Name", true, "", false); err == nil {
		t.Fatal("bad flag accepted")
	}
	// Without a schedule account a quiet run falls back to the account rules.
	if err := SaveAccounts(base, Accounts{Current: "sam"}); err != nil {
		t.Fatal(err)
	}
	if _, err := SelectAccount(base, "", false, "", true); !errors.As(err, &amb) {
		t.Fatalf("quiet without schedule account: %v", err)
	}
	if err := SaveAccounts(base, Accounts{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(base.AccountsFile()); !os.IsNotExist(err) {
		t.Fatalf("an empty account.json was kept: %v", err)
	}
}

func TestListAccounts(t *testing.T) {
	base := Paths{ConfigDir: t.TempDir(), DataDir: t.TempDir()}
	for _, dir := range []string{
		filepath.Join(base.ConfigDir, "accounts", "zed"),
		filepath.Join(base.DataDir, "accounts", "amy"),
		filepath.Join(base.DataDir, "accounts", "zed"),
		filepath.Join(base.DataDir, "accounts", "Not Valid"),
	} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	got, err := ListAccounts(base)
	if err != nil || !slices.Equal(got, []string{"amy", "zed"}) {
		t.Fatalf("accounts = %v, %v", got, err)
	}
	if !AccountExists(base, "amy") || AccountExists(base, "bob") || AccountExists(base, DefaultAccount) {
		t.Fatal("AccountExists wrong")
	}
}

func TestInherit(t *testing.T) {
	got, filled := Config{RedirectPort: 9000}.Inherit(Config{ClientID: "shared", RedirectPort: 8000})
	if got.ClientID != "shared" || got.RedirectPort != 9000 || len(filled) != 1 || filled[0] != "client_id" {
		t.Fatalf("inherit = %+v %v", got, filled)
	}
	if got, filled := (Config{ClientID: "own"}).Inherit(Config{ClientID: "shared"}); got.ClientID != "own" || len(filled) != 0 {
		t.Fatalf("own client_id replaced: %+v %v", got, filled)
	}
}
