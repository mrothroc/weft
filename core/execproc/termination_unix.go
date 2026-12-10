//go:build unix

package execproc

import (
	"errors"
	"runtime"
	"syscall"
	"unsafe"
)

// nativeChildExitReady leaves the child unreaped. A nonzero siginfo header with
// WEXITED means readiness only; it says nothing about descendants or drain.
func nativeChildExitReady(trap uintptr, pid int, options uintptr) (bool, error) {
	if pid <= 1 || int64(pid) > 1<<31-1 {
		return false, syscall.EINVAL
	}
	var info [16]uint64 // aligned storage for the native siginfo_t (at most 128 bytes).
	_, _, errno := syscall.Syscall6(trap, 1, uintptr(uint32(pid)), uintptr(unsafe.Pointer(&info)), options, 0, 0)
	runtime.KeepAlive(&info)
	if errno == syscall.EINTR {
		return false, nil
	}
	if errno != 0 {
		return false, errno
	}
	return info[0] != 0, nil
}

// signalProcessGroup is the shared kernel boundary. A signal is never drain
// evidence; in particular, EPERM is retained as a typed refusal with its phase.
func signalProcessGroup(pid int, signal syscall.Signal, send func(int, syscall.Signal) error) (bool, error) {
	if pid <= 1 {
		return false, nil
	}
	if err := send(-pid, signal); err != nil && !errors.Is(err, syscall.ESRCH) {
		if err == syscall.EPERM {
			phase := signal.String()
			if signal == syscall.SIGTERM {
				phase = "SIGTERM"
			}
			if signal == syscall.SIGKILL {
				phase = "SIGKILL"
			}
			return true, &startedGroupSignalRefusedError{group: pid, phase: phase, err: err}
		}
		return true, err
	}
	return true, nil
}
