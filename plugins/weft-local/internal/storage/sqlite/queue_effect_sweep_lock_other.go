//go:build !unix && !windows

package sqlite

import (
	"errors"
	"os"
)

func tryEffectSweepFileLock(*os.File) (bool, error) {
	return false, errors.New("cross-process effect reconciliation unavailable on this platform")
}
