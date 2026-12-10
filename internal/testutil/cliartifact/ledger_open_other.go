//go:build !unix

package cliartifact

import (
	"errors"
	"os"
)

// openLedger refuses a symlinked ledger, then opens it for appending.
func openLedger(path string) (*os.File, error) {
	if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return nil, unsupported("CLI driver ledger is a symlink")
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0600) // #nosec G304 G703 -- the validated, owner-fixed ledger path.
}
