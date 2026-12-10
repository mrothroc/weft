//go:build !unix && !windows

package admissionstore

import (
	"errors"
	"os"
)

func tryEffectLock(*os.File) (bool, error) {
	return false, errors.New("cross-process dispatch lifecycle lock unsupported on this platform")
}
