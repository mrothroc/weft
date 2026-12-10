//go:build !unix && !windows

package plugin

import (
	"errors"
	"os"
)

func tryBundledFileLock(*os.File) (bool, error) {
	return false, errors.New("cross-process bundled plugin lock unsupported on this platform")
}
