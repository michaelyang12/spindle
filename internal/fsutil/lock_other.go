//go:build !unix

package fsutil

import (
	"errors"
	"os"
)

func tryLock(*os.File) error {
	return errors.New("file locking is not supported on this platform")
}

func unlockFile(*os.File) {}
