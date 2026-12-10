//go:build darwin

package procidentity

import (
	"bytes"
	"errors"
	"time"

	"golang.org/x/sys/unix"
)

// These public kern.proc.pid values come from the Darwin SDK's sys/proc.h.
const (
	darwinSUGID = 0x100  // Process changed privileges since exec.
	darwinSIDL  = 1      // Process being created by fork.
	darwinSZOMB = 5      // Exited, awaiting collection by parent.
	darwinWEXIT = 0x2000 // Working on exiting; not yet a completed shutdown.
	darwinEXEC  = 0x4000 // Process called exec (first-exec fact, not an exec lock).
)

type darwinReader struct {
	kinfo        func(int) (*unix.KinfoProc, error)
	args         func(int) ([]byte, error)
	readError    func(int, error) error
	effectiveUID func() int
}

func systemDarwinReader() darwinReader {
	return darwinReader{
		kinfo:        func(pid int) (*unix.KinfoProc, error) { return unix.SysctlKinfoProc("kern.proc.pid", pid) },
		args:         func(pid int) ([]byte, error) { return unix.SysctlRaw("kern.procargs2", pid) },
		readError:    goneOrErr,
		effectiveUID: unix.Geteuid,
	}
}

func probe(pid int) (Identity, error) { return probeDarwin(pid, systemDarwinReader()) }

// probeDarwin never infers lifecycle from the executable-read errno. Arguments
// can disappear while a PID is still held by a zombie, and can be inherited
// before exec. A second kinfo read also prevents mixing two process instances.
func probeDarwin(pid int, reader darwinReader) (Identity, error) {
	identity, _, err := probeDarwinEvidence(pid, reader)
	return identity, err
}

// A snapshot observes one coherent attempt. It never waits for first exec or
// argument availability; Capture retains the separate waiting policy.
func probeDarwinEvidence(pid int, reader darwinReader) (Identity, darwinSnapshot, error) {
	snapshot, err := readDarwinSnapshot(pid, reader)
	if err != nil {
		return Identity{}, snapshot, err
	}
	return completeDarwinEvidence(pid, reader, snapshot)
}

type darwinSnapshot struct {
	kp           *unix.KinfoProc
	started      time.Time
	effectiveUID int
}

// readDarwinSnapshot does not read argv, so capture can recheck terminal state
// after consuming its finite argument-read allowance.
func readDarwinSnapshot(pid int, reader darwinReader) (darwinSnapshot, error) {
	uid := reader.effectiveUID()
	kp, err := readDarwinKinfo(pid, reader)
	if err != nil {
		return darwinSnapshot{}, err
	}
	started, err := darwinStart(pid, kp)
	if err != nil {
		return darwinSnapshot{}, err
	}
	snapshot := darwinSnapshot{kp: kp, started: started, effectiveUID: uid}
	return snapshot, classifyDarwin(pid, kp, started, nil)
}

func completeDarwinEvidence(pid int, reader darwinReader, before darwinSnapshot) (Identity, darwinSnapshot, error) {
	exe, readErr := darwinExe(pid, reader.args)
	after, err := readDarwinSnapshot(pid, reader)
	if after.started.IsZero() {
		return Identity{}, before, errors.Join(readErr, err)
	}
	if !before.started.Equal(after.started) {
		return Identity{}, after, &ReadError{PID: pid, Op: "coherent start identity", Err: errors.Join(readErr, errors.New("kernel start changed during probe"))}
	}
	// Preserve the syscall cause without a ReadError wrapper when lifecycle
	// evidence has answered why arguments were unavailable.
	if err != nil {
		var state *ProcessStateError
		if errors.As(err, &state) {
			state.Cause = errors.Unwrap(readErr)
		}
		return Identity{}, after, err
	}
	if readErr != nil {
		var read *ReadError
		// An empty executable path in a well-formed block is the same exec-window
		// uncertainty as EINVAL; every other decode failure stays fatal.
		unavailable := errors.As(readErr, &read) && ((read.Op == "sysctl kern.procargs2" && (errors.Is(read.Err, unix.EINVAL) || errors.Is(read.Err, unix.EIO) || errors.Is(read.Err, unix.ESRCH))) || errors.Is(read.Err, errEmptyExecutable))
		if unavailable && eligibleDarwinArgs(before, after) {
			return Identity{}, after, &ProcessStateError{PID: pid, Identity: Identity{StartedAt: after.started}, Kind: ErrProcessArgsUnavailable, Cause: read.Err}
		}
		return Identity{}, after, readErr
	}
	return Identity{StartedAt: before.started, Exe: exe}, after, nil
}

func eligibleDarwinArgs(before, after darwinSnapshot) bool {
	// Measured on macOS 26.5.1 / Darwin 25.5.0 arm64: live executed processes
	// returned EINVAL across exec with unchanged start and no P_WEXIT. XNU
	// 12377.121.6 execve documents a proc_find-visible, IPC-inactive window
	// before ipc_task_enable (bsd/kern/kern_exec.c:6175); public flags do not
	// expose activation. Same-UID/no-SUGID evidence excludes known UID denial,
	// but persistent EINVAL remains uncertainty, never proof of exec or exit.
	return before.effectiveUID == after.effectiveUID &&
		int64(before.kp.Eproc.Ucred.Uid) == int64(before.effectiveUID) && int64(after.kp.Eproc.Ucred.Uid) == int64(before.effectiveUID) &&
		before.kp.Proc.P_flag&darwinSUGID == 0 && after.kp.Proc.P_flag&darwinSUGID == 0
}

func readDarwinKinfo(pid int, reader darwinReader) (*unix.KinfoProc, error) {
	kp, err := reader.kinfo(pid)
	if err != nil {
		// x/sys translates an absent (zero-length) kinfo buffer to EIO, not
		// ESRCH. Only independent existence evidence authorizes Gone/pruning.
		return nil, reader.readError(pid, &ReadError{PID: pid, Op: "sysctl kern.proc.pid", Err: err})
	}
	if kp == nil {
		return nil, &ReadError{PID: pid, Op: "sysctl kern.proc.pid", Err: errors.New("empty kinfo snapshot")}
	}
	return kp, nil
}

func darwinStart(pid int, kp *unix.KinfoProc) (time.Time, error) {
	tv := kp.Proc.P_starttime
	if tv.Sec <= 0 || tv.Usec < 0 || tv.Usec >= 1_000_000 {
		return time.Time{}, &ReadError{PID: pid, Op: "kernel start time", Err: errors.New("invalid start timestamp")}
	}
	return time.Unix(int64(tv.Sec), int64(tv.Usec)*1000), nil
}

func classifyDarwin(pid int, kp *unix.KinfoProc, started time.Time, cause error) error {
	var kind error
	switch {
	case kp.Proc.P_stat == darwinSZOMB:
		kind = ErrProcessExited
	case kp.Proc.P_flag&darwinWEXIT != 0:
		kind = ErrProcessExiting
	case kp.Proc.P_stat == darwinSIDL || kp.Proc.P_flag&darwinEXEC == 0:
		// Measured on macOS 26.5.1 / Darwin 25.5.0 arm64: a pipe-held fork
		// child with P_EXEC clear returned its parent's inherited argv from
		// procargs2 successfully. A successful argv read is not first-exec proof.
		kind = ErrProcessNotExec
	default:
		return nil
	}
	state := &ProcessStateError{PID: pid, Identity: Identity{StartedAt: started}, Kind: kind, Cause: cause}
	if kind == ErrProcessNotExec {
		state.credentials = darwinExecCredentials(kp)
	}
	return state
}

func darwinExe(pid int, args func(int) ([]byte, error)) (string, error) {
	raw, err := args(pid)
	if err != nil {
		return "", &ReadError{PID: pid, Op: "sysctl kern.procargs2", Err: err}
	}
	// Layout: [int32 argc][exe path NUL][argv...]. The exe must be nonempty.
	if len(raw) >= 4 {
		i := bytes.IndexByte(raw[4:], 0)
		if i > 0 {
			return string(raw[4 : 4+i]), nil
		}
		if i == 0 {
			return "", &ReadError{PID: pid, Op: "decode kern.procargs2", Err: errEmptyExecutable}
		}
	}
	return "", &ReadError{PID: pid, Op: "decode kern.procargs2", Err: errors.New("malformed argument block")}
}

// errEmptyExecutable is a well-formed argument block with an empty executable
// path, as a process caught mid-exec returns it.
var errEmptyExecutable = errors.New("missing executable path")
