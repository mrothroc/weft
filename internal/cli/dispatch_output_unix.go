//go:build darwin || linux

package cli

import (
	"context"
	"errors"
	"io"
	"os"
	"sync"
	"time"

	"golang.org/x/sys/unix"
	"wefthq.dev/weft/internal/contextio"
)

type dispatchPollWriter struct {
	file     *os.File
	blocking bool
}

func (w *dispatchPollWriter) Write(p []byte) (int, error) { return w.file.Write(p) }
func (w *dispatchPollWriter) WriteContext(ctx context.Context, p []byte) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if w.blocking {
		return w.file.Write(p)
	}
	n, _, err := contextio.Write(ctx, w.file, p, nil)
	return n, err
}
func dispatchFileWriter(file *os.File) (io.Writer, func() error, error) {
	info, err := file.Stat()
	if err != nil {
		return nil, nil, err
	}
	if info.Mode().IsRegular() {
		return &dispatchPollWriter{file: file, blocking: true}, func() error { return nil }, nil
	}
	conn, err := file.SyscallConn()
	if err != nil {
		return nil, nil, err
	}
	var flags, fd int
	var duplicateErr error
	controlErr := conn.Control(func(rawFD uintptr) {
		flags, duplicateErr = unix.FcntlInt(rawFD, unix.F_GETFL, 0)
		if duplicateErr == nil {
			fd, duplicateErr = unix.FcntlInt(rawFD, unix.F_DUPFD_CLOEXEC, 0)
		}
	})
	if err := errors.Join(controlErr, duplicateErr); err != nil {
		return nil, nil, err
	}
	if fd < 0 {
		return nil, nil, errors.New("foreground output duplication returned a negative descriptor")
	}
	changedFlags := flags&unix.O_NONBLOCK == 0
	if changedFlags {
		if err := unix.SetNonblock(fd, true); err != nil {
			_ = unix.Close(fd)
			return nil, nil, err
		}
	}
	// The nonnegative int descriptor fits in uintptr on supported platforms.
	owned := os.NewFile(uintptr(fd), "foreground-output")
	setFlags := func(flags int) error {
		var restoreErr error
		ownedConn, connErr := owned.SyscallConn()
		if connErr == nil {
			connErr = ownedConn.Control(func(rawFD uintptr) {
				_, restoreErr = unix.FcntlInt(rawFD, unix.F_SETFL, flags)
			})
		}
		return errors.Join(connErr, restoreErr)
	}
	var closeOnce sync.Once
	var closeErr error
	closeOwned := func() error {
		closeOnce.Do(func() { closeErr = errors.Join(setFlags(flags), owned.Close()) })
		return closeErr
	}
	writer := &dispatchPollWriter{file: owned}
	if err := owned.SetWriteDeadline(time.Time{}); err != nil {
		if !errors.Is(err, os.ErrNoDeadline) {
			return nil, nil, errors.Join(err, closeOwned())
		}
		// Duplication shares descriptor flags with the borrowed file. A device
		// outside the poller needs blocking writes, with original flags restored
		// when the owned descriptor closes.
		if err := setFlags(flags &^ unix.O_NONBLOCK); err != nil {
			return nil, nil, errors.Join(err, closeOwned())
		}
		writer.blocking = true
	}
	return writer, closeOwned, nil
}
