//go:build darwin || linux

package cli

import (
	"fmt"
	"os"
	"wefthq.dev/weft/internal/redaction"

	"golang.org/x/sys/unix"
)

func duplicateCaptureFile(f *os.File) (*os.File, error) {
	conn, err := f.SyscallConn()
	if err != nil {
		return nil, err
	}
	var fd int
	var callErr error
	err = conn.Control(func(n uintptr) { fd, callErr = unix.FcntlInt(n, unix.F_DUPFD_CLOEXEC, 3) })
	if err != nil {
		return nil, err
	}
	if callErr != nil {
		return nil, callErr
	}
	return os.NewFile(uintptr(fd), "capture-owned"), nil // #nosec G115 -- F_DUPFD_CLOEXEC returned a valid nonnegative descriptor.
}

func consumeCaptureFile(fd int, write bool) (*os.File, error) {
	if fd < 3 || fd > 1024 {
		return nil, fmt.Errorf("invalid inherited capture descriptor")
	}
	f := os.NewFile(uintptr(fd), "capture-inherited")
	if f == nil {
		return nil, fmt.Errorf("invalid capture descriptor")
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeNamedPipe == 0 {
		return nil, fmt.Errorf("capture descriptor is not a pipe")
	}
	flags, err := unix.FcntlInt(uintptr(fd), unix.F_GETFL, 0)
	if err != nil {
		return nil, err
	}
	want := unix.O_RDONLY
	if write {
		want = unix.O_WRONLY
	}
	if flags&unix.O_ACCMODE != want {
		return nil, fmt.Errorf("capture descriptor direction mismatch")
	}
	n, err := unix.FcntlInt(uintptr(fd), unix.F_DUPFD_CLOEXEC, 3)
	if err != nil {
		return nil, err
	}
	if err = unix.SetNonblock(n, true); err != nil {
		_ = unix.Close(n)
		return nil, err
	}
	return os.NewFile(uintptr(n), "capture-pollable"), nil // #nosec G115 -- F_DUPFD_CLOEXEC returned a valid nonnegative descriptor.
}

func writeStartupDecision(f *os.File, p []byte) error {
	m, err := redaction.Environment(os.Environ())
	if err != nil {
		return err
	}
	if err := redaction.ValidateGenerated(m, string(p)); err != nil {
		return err
	}
	conn, err := f.SyscallConn()
	if err != nil {
		return err
	}
	var callErr error
	err = conn.Control(func(fd uintptr) {
		if e := unix.SetNonblock(int(fd), true); e != nil { // #nosec G115 -- SyscallConn supplies a small OS descriptor.
			callErr = e
			return
		}
		n, e := unix.Write(int(fd), p) // #nosec G115 -- SyscallConn supplies a small OS descriptor.
		if e != nil {
			callErr = e
		} else if n != len(p) {
			callErr = fmt.Errorf("partial startup decision")
		}
	})
	if err != nil {
		return err
	}
	return callErr
}
