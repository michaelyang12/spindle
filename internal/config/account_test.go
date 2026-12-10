package config

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestAccountPaths(t *testing.T) {
	base := Paths{ConfigDir: "/cfg/spindle", DataDir: "/data/spindle"}
	if base.Account(DefaultAccount) != base {
		t.Fatalf("default account moved: %+v", base.Account(DefaultAccount))
	}
	b := base.Account("sam")
	if b.TokenFile() != "/cfg/spindle/accounts/sam/token.json" || b.DBFile() != "/data/spindle/accounts/sam/spindle.db" ||
		b.LogFile() != "/data/spindle/accounts/sam/sync.log" || b.SyncLock() != "/data/spindle/accounts/sam/sync.lock" {
		t.Fatalf("account paths = %+v", b)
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

func TestSelectAccountPrecedence(t *testing.T) {
	base := Paths{ConfigDir: t.TempDir(), DataDir: t.TempDir()}
	sel := func(flag string, flagSet bool, env string, useSaved bool) Selection {
		t.Helper()
		s, err := SelectAccount(base, flag, flagSet, env, useSaved)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	if s := sel("", false, "", true); s != (Selection{DefaultAccount, FromFallback}) || s.Explicit() {
		t.Fatalf("nothing set = %+v", s)
	}
	if err := SaveCurrent(base, "saved"); err != nil {
		t.Fatal(err)
	}
	if s := sel("", false, "", true); s != (Selection{"saved", FromSaved}) {
		t.Fatalf("saved = %+v", s)
	}
	if s := sel("", false, "", false); s != (Selection{DefaultAccount, FromFallback}) {
		t.Fatalf("saved ignored = %+v", s)
	}
	if s := sel("", false, "env", true); s != (Selection{"env", FromEnv}) {
		t.Fatalf("env = %+v", s)
	}
	if s := sel("flag", true, "env", true); s != (Selection{"flag", FromFlag}) {
		t.Fatalf("flag = %+v", s)
	}
	if s := sel("default", true, "env", true); s != (Selection{DefaultAccount, FromFlag}) || !s.Explicit() {
		t.Fatalf("flag default = %+v", s)
	}
	if _, err := SelectAccount(base, "Bad Name", true, "", true); err == nil {
		t.Fatal("bad flag accepted")
	}
	if err := SaveCurrent(base, DefaultAccount); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(base.CurrentFile()); !os.IsNotExist(err) {
		t.Fatalf("saving the default account kept the file: %v", err)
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
	if err != nil || !slices.Equal(got, []string{"default", "amy", "zed"}) {
		t.Fatalf("accounts = %v, %v", got, err)
	}
	if !AccountExists(base, "amy") || AccountExists(base, "bob") || !AccountExists(base, DefaultAccount) {
		t.Fatal("AccountExists wrong")
	}
}

func TestInherit(t *testing.T) {
	got, filled := Config{RedirectPort: 9000}.Inherit(Config{ClientID: "base", RedirectPort: 8000})
	if got.ClientID != "base" || got.RedirectPort != 9000 || len(filled) != 1 || filled[0] != "client_id" {
		t.Fatalf("inherit = %+v %v", got, filled)
	}
	if got, filled := (Config{ClientID: "own"}).Inherit(Config{ClientID: "base"}); got.ClientID != "own" || len(filled) != 0 {
		t.Fatalf("own client_id replaced: %+v %v", got, filled)
	}
}
