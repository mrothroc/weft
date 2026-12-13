//go:build !unix && !windows

package sqlite

import (
	"errors"
	"os"
)

func tryReleaseProducerFileLock(*os.File) (bool, error) {
	return false, errors.New("cross-process release review lock unavailable on this platform")
}
