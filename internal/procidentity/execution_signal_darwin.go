//go:build darwin && arm64

package procidentity

import (
	"context"
	"runtime"
	"syscall"
	"unsafe"

	"wefthq.dev/weft/core/execproc"
)

// Darwin's libproc wrapper issues these proc_info operations. The combined row
// is proc_bsdinfowithuniqid; signal_audittoken checks the PID version in-kernel.
// Native errors are report-only: never substitute a reusable PID/group kill.
const (
	procInfoPIDInfo            = 2
	procPIDBSDInfoWithUniqueID = 18
	procInfoSignalAuditToken   = 0x11
)

func executionSignal(ctx context.Context, id execproc.ProcessIdentity) error {
	return signalWithAuditToken(ctx, id, readSignalAuditIdentity, sendSignalAuditToken)
}

func readSignalAuditIdentity(pid int) ([]byte, error) {
	if pid <= 1 || pid > 1<<31-1 {
		return nil, ErrProcessUnverifiable
	}
	row := make([]byte, 192)
	n, _, errno := syscall.Syscall6(syscall.SYS_PROC_INFO, procInfoPIDInfo, uintptr(pid), procPIDBSDInfoWithUniqueID, 0, uintptr(unsafe.Pointer(&row[0])), uintptr(len(row)))
	runtime.KeepAlive(row)
	if errno != 0 {
		return nil, errno
	}
	if n != uintptr(len(row)) {
		return nil, ErrProcessUnverifiable
	}
	return row, nil
}

func sendSignalAuditToken(token *[8]uint32) error {
	_, _, errno := syscall.Syscall6(syscall.SYS_PROC_INFO, procInfoSignalAuditToken, 0, uintptr(syscall.SIGKILL), 0, uintptr(unsafe.Pointer(token)), unsafe.Sizeof(*token))
	runtime.KeepAlive(token)
	if errno != 0 {
		return errno
	}
	return nil
}
