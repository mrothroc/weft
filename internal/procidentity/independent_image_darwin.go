//go:build darwin

package procidentity

import (
	"errors"
	"os"
	"runtime"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
	"wefthq.dev/weft/core/timefmt"
)

// proc_info(PROC_INFO_CALL_PIDINFO, pid, PROC_PIDPATHINFO) is what libproc's
// proc_pidpath issues; the buffer is PROC_PIDPATHINFO_MAXSIZE (4 * MAXPATHLEN).
const (
	darwinProcInfoPIDInfo = 2
	darwinProcPIDPathInfo = 11
	darwinPIDPathMaxSize  = 4096
)

func darwinImagePath(pid int) (string, error) {
	if pid <= 1 || pid > 1<<31-1 {
		return "", ErrProcessUnverifiable
	}
	buf := make([]byte, darwinPIDPathMaxSize)
	_, _, errno := syscall.Syscall6(syscall.SYS_PROC_INFO, darwinProcInfoPIDInfo, uintptr(pid), darwinProcPIDPathInfo, 0, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	runtime.KeepAlive(buf)
	if errno != 0 {
		return "", errno
	}
	return unix.ByteSliceToString(buf), nil
}

func resolveIndependentImage(row NativeProcess) (string, error) {
	return darwinIndependentImage(row, systemDarwinReader().kinfo, darwinImagePath, darwinImageExists)
}

func darwinImageExists(path string) error {
	info, err := os.Stat(path)
	if err == nil && !info.Mode().IsRegular() {
		err = errors.New("image is not a regular file")
	}
	return err
}

func darwinIndependentImage(row NativeProcess, kinfo func(int) (*unix.KinfoProc, error), path func(int) (string, error), exists func(string) error) (string, error) {
	state := row.pendingExecState()
	if state == nil {
		return "", ErrProcessUnverifiable
	}
	pid := row.Process.PID
	witness := func() error {
		kp, err := kinfo(pid)
		if err != nil {
			return err
		}
		if kp == nil {
			return ErrProcessUnverifiable
		}
		birth, err := darwinStart(pid, kp)
		if err != nil {
			return err
		}
		if timefmt.Format(birth) != row.Process.Birth || int(kp.Proc.P_pid) != pid ||
			int(kp.Eproc.Ppid) != row.Process.ParentPID || int(kp.Eproc.Pgid) != row.Process.Group ||
			int64(kp.Eproc.Ucred.Uid) != row.UID || kp.Proc.P_flag&darwinSUGID != 0 || darwinExecCredentials(kp) != state.credentials {
			return errors.New("birth, topology or credentials changed since the census")
		}
		// Only a live process still before its first exec keeps the inherited image.
		if !errors.Is(classifyDarwin(pid, kp, birth, nil), ErrProcessNotExec) {
			return errors.New("the process is no longer before its first exec")
		}
		return nil
	}
	return bracketedImage(witness, func() (string, error) { return path(pid) }, exists)
}
