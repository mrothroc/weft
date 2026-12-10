package procidentity

import (
	"strconv"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/timefmt"
)

// linuxIndependentExecState classifies a native stat row before reading its
// executable or argv. A kernel thread cannot complete a userspace first exec.
func linuxIndependentExecState(pid int, fields []string, boot int64) (execproc.ProcessIdentity, error) {
	row, err := linuxProcessIdentity(pid, fields, boot)
	if err != nil {
		return row, err
	}
	flags, err := strconv.ParseUint(fields[6], 10, 64)
	if err != nil {
		return row, &ReadError{PID: pid, Op: "independent exec flags", Err: err}
	}
	if flags&linuxKernelThread != 0 {
		return row, ErrProcessUnverifiable
	}
	var state error
	switch {
	case row.Zombie:
		state = ErrProcessExited
	case flags&linuxForkNoExec != 0:
		state = ErrProcessNotExec
	default:
		return row, nil
	}
	birth, err := timefmt.Parse(row.Birth)
	if err != nil {
		return row, err
	}
	return row, &ProcessStateError{PID: pid, Identity: Identity{StartedAt: birth}, Kind: state}
}

func holdLinuxPreExec(row NativeProcess) (Identity, string, error) {
	// Backlog 675_546_152_136_427_759 tracks Linux exec notifications.
	return Identity{}, "", row.ReadError
}
