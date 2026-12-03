//go:build !unix

package fsutil

import "os"

func tryLock(*os.File) error {
	return ErrUnsupported
}

func unlockFile(*os.File) {}
