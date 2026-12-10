//go:build unix

package executor

import (
	"errors"
	"os"
	"syscall"
)

func tryWorktreeFileLock(f *os.File) (bool, error) {
	// File descriptors on these platforms fit in int.
	err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) //nolint:gosec // G115: an OS file descriptor fits in int.
	if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
		return false, nil
	}
	return err == nil, err
}
