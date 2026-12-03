package cli

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"time"

	"github.com/michaelyang12/spindle/internal/contract"
	"github.com/michaelyang12/spindle/internal/fsutil"
)

// takeSyncLock takes sync.lock (G6) for this process, waiting up to wait,
// and records in the lock file who holds it: the command, its argv, the
// process ID and when it started.
func (a *app) takeSyncLock(ctx context.Context, wait time.Duration, started time.Time) (unlock func(), err error) {
	argv := append([]string{"spindle"}, a.argv...)
	holder := contract.LockHolder{Command: commandOf(argv), Argv: argv, PID: os.Getpid(), StartedAt: contract.Time(started)}
	info, err := json.Marshal(holder)
	if err != nil {
		return nil, err
	}
	return fsutil.LockWithInfo(ctx, a.paths.SyncLock(), wait, info)
}

// syncLockHolder reads who holds sync.lock from its file; nil when the
// file cannot be read or holds no valid record.
func (a *app) syncLockHolder() *contract.LockHolder {
	data, err := fsutil.ReadLockInfo(a.paths.SyncLock())
	if err != nil || len(data) == 0 {
		return nil
	}
	var h contract.LockHolder
	if json.Unmarshal(data, &h) != nil || h.PID < 1 || h.Command == "" || h.StartedAt == "" {
		return nil
	}
	if h.Argv == nil {
		h.Argv = []string{}
	}
	return &h
}

// syncLockState reports whether another process holds sync.lock, and who.
// It probes by trying the lock once without waiting.
func (a *app) syncLockState() (held bool, holder *contract.LockHolder) {
	unlock, err := fsutil.Lock(context.Background(), a.paths.SyncLock(), 0)
	if err == nil {
		unlock()
		return false, nil
	}
	if !errors.Is(err, fsutil.ErrLocked) {
		return false, nil
	}
	return true, a.syncLockHolder()
}

// syncLockedError reports sync.lock held by another process, naming the
// holder when its record could be read.
func syncLockedError(msg string, holder *contract.LockHolder) error {
	var h any
	if holder != nil {
		h = holder
	}
	return &cliError{err: errors.New(msg), code: contract.Locked, details: map[string]any{"lock": "sync", "holder": h}}
}
