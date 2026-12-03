package fsutil

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// WriteFileAtomic writes data to a temp file in the same directory and renames
// it over path, so readers never see a partial file.
func WriteFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err := f.Chmod(perm); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

var ErrLocked = errors.New("lock is held by another process")

// ErrUnsupported means file locking is not available on this platform.
var ErrUnsupported = errors.New("file locking is not supported on this platform")

// Lock takes an exclusive advisory lock on path, retrying until timeout or
// ctx is done. A zero timeout tries once and returns ErrLocked if the lock is
// busy.
func Lock(ctx context.Context, path string, timeout time.Duration) (unlock func(), err error) {
	f, err := lockFile(ctx, path, timeout)
	if err != nil {
		return nil, err
	}
	return func() { unlockFile(f); f.Close() }, nil
}

// LockWithInfo is Lock, and once the lock is taken it writes info into the
// lock file, so that others can tell who holds it (ReadLockInfo). unlock
// empties the file before releasing the lock.
func LockWithInfo(ctx context.Context, path string, timeout time.Duration, info []byte) (unlock func(), err error) {
	f, err := lockFile(ctx, path, timeout)
	if err != nil {
		return nil, err
	}
	if err := writeAt0(f, info); err != nil {
		unlockFile(f)
		f.Close()
		return nil, err
	}
	return func() { f.Truncate(0); unlockFile(f); f.Close() }, nil
}

func writeAt0(f *os.File, data []byte) error {
	if err := f.Truncate(0); err != nil {
		return err
	}
	_, err := f.WriteAt(data, 0)
	return err
}

// ReadLockInfo returns what the holder of the lock at path wrote into it
// (empty when the lock is free or its holder wrote nothing).
func ReadLockInfo(path string) ([]byte, error) {
	return os.ReadFile(path)
}

func lockFile(ctx context.Context, path string, timeout time.Duration) (*os.File, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(timeout)
	for {
		err := tryLock(f)
		if err == nil {
			return f, nil
		}
		if !errors.Is(err, ErrLocked) {
			f.Close()
			return nil, fmt.Errorf("locking %s: %w", path, err)
		}
		if !time.Now().Before(deadline) {
			f.Close()
			return nil, ErrLocked
		}
		select {
		case <-ctx.Done():
			f.Close()
			return nil, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}
