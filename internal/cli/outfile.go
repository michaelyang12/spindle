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
	if !overwrite {
		if _, err := os.Lstat(path); err == nil {
			return &cliError{err: fmt.Errorf("%s already exists; nothing was written", path), code: contract.OutputExists,
				fix: retry, note: "pass --overwrite to replace it, or choose another path", details: map[string]any{"path": path}}
		} else if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return fsutil.WriteFileAtomic(path, data, 0o644)
}
