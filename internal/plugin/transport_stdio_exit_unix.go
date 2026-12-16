//go:build darwin || linux

package plugin

import (
	"runtime"
	"syscall"
	"unsafe"
)

// cldDumped is the highest si_code that reports termination: CLD_EXITED,
// CLD_KILLED and CLD_DUMPED are 1 to 3 on darwin and linux.
const cldDumped = 3

// pluginProcessExited reports whether the direct child has exited without
// reaping it. WNOWAIT leaves the zombie so cmd.Wait remains the sole reaper.
// Darwin also reports a stopped child despite WEXITED, so si_code decides: a
// paused plugin is still alive.
func pluginProcessExited(pid int) (bool, error) {
	if pid <= 1 || int64(pid) > 1<<31-1 {
		return false, syscall.EINVAL
	}
	// Storage for the native siginfo_t (at most 128 bytes), which starts with
	// int32 si_signo, si_errno and si_code on darwin and linux amd64/arm64.
	var info struct {
		signo, errno, code int32
		_                  int32
		_                  [14]uint64
	}
	_, _, errno := syscall.Syscall6(syscall.SYS_WAITID, 1, uintptr(uint32(pid)), uintptr(unsafe.Pointer(&info)), syscall.WEXITED|syscall.WNOHANG|syscall.WNOWAIT, 0, 0)
	runtime.KeepAlive(&info)
	if errno == syscall.EINTR {
		return false, nil
	}
	if errno != 0 {
		return false, errno
	}
	return info.signo != 0 && info.code >= 1 && info.code <= cldDumped, nil
}
