//go:build !darwin && !dragonfly && !freebsd && !linux && !netbsd && !openbsd

package storepaths

import (
	"context"
	"errors"
	"os"
	"time"
)

func lockProjectDescriptor(_ context.Context, _ *os.File, _ bool, _ time.Time) error {
	return errors.New("project store locking is unsupported on this platform")
}

func ownsProjectLock(os.FileInfo) bool { return false }
