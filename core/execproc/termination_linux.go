package execproc

import "syscall"

func engineTerminationSupported() bool { return true }

func childExitReady(pid int) (bool, error) {
	return nativeChildExitReady(syscall.SYS_WAITID, pid, syscall.WEXITED|syscall.WNOHANG|syscall.WNOWAIT)
}
