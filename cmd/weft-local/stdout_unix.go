//go:build unix

package main

import (
	"errors"
	"fmt"
	"os"
	"time"

	"golang.org/x/sys/unix"
)

// The host passes stdout as an inherited pipe. Register a nonblocking copy
// with the Go poller before serving so shutdown can interrupt backpressure.
func protocolStdout(file *os.File) (*os.File, func(), error) {
	info, err := file.Stat()
	if err != nil {
		return nil, nil, err
	}
	if info.Mode()&os.ModeNamedPipe == 0 {
		return file, func() {}, nil
	}
	raw, err := file.SyscallConn()
	if err != nil {
		return nil, nil, err
	}
	var fd, flags int
	var setupErr error
	if err := raw.Control(func(original uintptr) {
		flags, setupErr = unix.FcntlInt(original, unix.F_GETFL, 0)
		if setupErr == nil {
			fd, setupErr = unix.FcntlInt(original, unix.F_DUPFD_CLOEXEC, 3)
		}
	}); err != nil || setupErr != nil {
		return nil, nil, fmt.Errorf("duplicate plugin stdout: %w", errors.Join(err, setupErr))
	}
	if err := unix.SetNonblock(fd, true); err != nil {
		_ = unix.Close(fd)
		return nil, nil, fmt.Errorf("set plugin stdout nonblocking: %w", err)
	}
	output := os.NewFile(uintptr(fd), "plugin-stdout")
	release := func() {
		_ = raw.Control(func(original uintptr) { _, _ = unix.FcntlInt(original, unix.F_SETFL, flags) })
		_ = output.Close()
	}
	if err := output.SetWriteDeadline(time.Time{}); err != nil {
		release()
		return nil, nil, fmt.Errorf("probe plugin stdout deadline: %w", err)
	}
	return output, release, nil
}
