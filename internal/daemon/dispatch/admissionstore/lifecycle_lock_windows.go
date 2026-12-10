//go:build windows

package admissionstore

import (
	"errors"
	"golang.org/x/sys/windows"
	"os"
)

// Closing the handle releases this one-byte exclusive lock, including on process exit.
func tryEffectLock(f *os.File) (bool, error) {
	var overlapped windows.Overlapped
	err := windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &overlapped)
	if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
		return false, nil
	}
	return err == nil, err
}
