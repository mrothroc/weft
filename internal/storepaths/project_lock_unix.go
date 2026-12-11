//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package storepaths

import (
	"context"
	"errors"
	"os"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

func lockProjectDescriptor(ctx context.Context, file *os.File, exclusive bool, deadline time.Time) error {
	mode := unix.LOCK_SH
	if exclusive {
		mode = unix.LOCK_EX
	}
	conn, err := file.SyscallConn()
	if err != nil {
		return err
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		var lockErr error
		if err := conn.Control(func(fd uintptr) {
			lockErr = unix.Flock(int(fd), mode|unix.LOCK_NB)
		}); err != nil {
			return err
		}
		switch {
		case errors.Is(lockErr, unix.EWOULDBLOCK), errors.Is(lockErr, unix.EAGAIN):
			if exclusive {
				return ErrProjectStoreBusy
			}
			lockErr = ErrProjectStoreLockTimeout
		case exclusive || !errors.Is(lockErr, unix.EINTR):
			return lockErr
		}
		if remaining := time.Until(deadline); remaining > 0 {
			timer := time.NewTimer(min(20*time.Millisecond, remaining))
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			}
			if time.Now().Before(deadline) {
				continue
			}
		}
		return lockErr
	}
}

func ownsProjectLock(info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && int64(st.Uid) == int64(os.Geteuid())
}
