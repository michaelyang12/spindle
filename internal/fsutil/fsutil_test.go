package fsutil

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestWriteFileAtomicPerm(t *testing.T) {
	p := filepath.Join(t.TempDir(), "sub", "token.json")
	if err := WriteFileAtomic(p, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("perm = %v", info.Mode().Perm())
	}
	if err := WriteFileAtomic(p, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(p)
	if string(b) != "new" {
		t.Fatalf("content = %q", b)
	}
	entries, _ := os.ReadDir(filepath.Dir(p))
	if len(entries) != 1 {
		t.Fatalf("temp files left behind: %v", entries)
	}
}

func TestLockExcludes(t *testing.T) {
	p := filepath.Join(t.TempDir(), "x.lock")
	unlock, err := Lock(context.Background(), p, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Lock(context.Background(), p, 0); !errors.Is(err, ErrLocked) {
		t.Fatalf("second lock err = %v", err)
	}
	unlock()
	unlock2, err := Lock(context.Background(), p, 0)
	if err != nil {
		t.Fatalf("relock: %v", err)
	}
	unlock2()
}

func TestLockHonoursContext(t *testing.T) {
	p := filepath.Join(t.TempDir(), "x.lock")
	unlock, err := Lock(context.Background(), p, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Lock(ctx, p, time.Minute); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
}

func TestLockWithInfoRecordsHolder(t *testing.T) {
	p := filepath.Join(t.TempDir(), "x.lock")
	if err := os.WriteFile(p, []byte("a stale holder written long before"), 0o600); err != nil {
		t.Fatal(err)
	}
	unlock, err := LockWithInfo(context.Background(), p, 0, []byte(`{"pid":1}`))
	if err != nil {
		t.Fatal(err)
	}
	if info, err := ReadLockInfo(p); err != nil || string(info) != `{"pid":1}` {
		t.Fatalf("while held: %q %v", info, err)
	}
	if _, err := Lock(context.Background(), p, 0); !errors.Is(err, ErrLocked) {
		t.Fatalf("second lock: %v", err)
	}
	unlock()
	if info, err := ReadLockInfo(p); err != nil || len(info) != 0 {
		t.Fatalf("after unlock: %q %v", info, err)
	}
}
