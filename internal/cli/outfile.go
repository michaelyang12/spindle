package cli

import (
	"errors"
	"fmt"
	"io/fs"
	"os"

	"github.com/michaelyang12/spindle/internal/contract"
	"github.com/michaelyang12/spindle/internal/fsutil"
)

// writeOutputFile writes data to path atomically (G10): readers see the old
// file or the new one, never a part. An existing path is refused with
// output_exists unless overwrite; retry is the command line that passes
// --overwrite.
func writeOutputFile(path string, data []byte, overwrite bool, retry string) error {
	if err := refuseExisting(path, overwrite, retry); err != nil {
		return err
	}
	return fsutil.WriteFileAtomic(path, data, 0o644)
}

// refuseExisting fails with output_exists when path exists and overwrite is
// not set.
func refuseExisting(path string, overwrite bool, retry string) error {
	if overwrite {
		return nil
	}
	if _, err := os.Lstat(path); err == nil {
		return &cliError{err: fmt.Errorf("%s already exists; nothing was written", path), code: contract.OutputExists,
			fix: retry, note: "pass --overwrite to replace it, or choose another path", details: map[string]any{"path": path}}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}
