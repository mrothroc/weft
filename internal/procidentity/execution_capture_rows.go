package procidentity

import (
	"context"
	"errors"
	"strconv"
	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/timefmt"
)

func executionCaptureWith(ctx context.Context, pid int, capture func(context.Context, int) (Identity, error), topology func(context.Context, int) (execproc.ProcessIdentity, error)) (execproc.ProcessIdentity, error) {
	identity, err := capture(ctx, pid)
	if err != nil {
		return execproc.ProcessIdentity{}, err
	}
	process, err := topology(ctx, pid)
	if err != nil {
		return execproc.ProcessIdentity{}, err
	}
	if process.PID == pid {
		if process.Birth != timefmt.Format(identity.StartedAt) || process.Zombie {
			return execproc.ProcessIdentity{}, &ReadError{PID: pid, Op: "coherent capture birth", Err: errors.New("process identity changed during topology capture")}
		}
		return process, nil
	}
	return execproc.ProcessIdentity{}, &ReadError{PID: pid, Op: "capture topology", Err: errors.New("captured PID absent from census")}
}

// Linux stat field 9 exposes task flags (sched.h). copy_process sets
// PF_FORKNOEXEC; begin_new_exec clears it after replacing the inherited mm.
// Inherited comm/exe names alone cannot prove first exec.
const (
	linuxForkNoExec   = 0x00000040
	linuxKernelThread = 0x00200000
)

func linuxStatFlags(pid int, fields []string) (uint64, error) {
	if len(fields) <= 6 {
		return 0, &ReadError{PID: pid, Op: "capture exec flags", Err: errors.New("missing kernel flags")}
	}
	flags, err := strconv.ParseUint(fields[6], 10, 64)
	if err != nil {
		return 0, &ReadError{PID: pid, Op: "capture exec flags", Err: err}
	}
	return flags, nil
}

func linuxExecuted(pid int, fields []string) error {
	flags, err := linuxStatFlags(pid, fields)
	if err != nil {
		return err
	}
	switch {
	case flags&linuxKernelThread != 0:
		// A kernel thread can never complete a userspace exec. Keep the
		// pre-wait classification rather than poll for an exec that cannot come.
		return &ProcessStateError{PID: pid, Kind: ErrProcessNotExec}
	case flags&linuxForkNoExec != 0 && (fields[0] == "Z" || fields[0] == "X"):
		// Forked and exited before its first exec: an exited task, not a
		// pending exec.
		return &ProcessStateError{PID: pid, Kind: ErrProcessExited}
	case flags&linuxForkNoExec != 0:
		return &ProcessStateError{PID: pid, Kind: ErrProcessNotExec}
	}
	return nil
}

// linuxWaitsForExec reports whether a not-yet-executed row should keep the
// first-exec wait alive. Only a live, non-kernel task that still carries
// PF_FORKNOEXEC can reach execve; a kernel thread never can. A zombie or dead
// task is classified ErrProcessExited by linuxExecuted before this predicate is
// consulted, so it returns here only defensively.
func linuxWaitsForExec(pid int, fields []string) bool {
	flags, err := linuxStatFlags(pid, fields)
	if err != nil || flags&linuxKernelThread != 0 || flags&linuxForkNoExec == 0 {
		return false
	}
	return fields[0] != "Z" && fields[0] != "X"
}

// executionCaptureLinuxRows captures a started child's executed identity. It
// first waits for the child's first exec, because cmd.Start returns once
// clone(2) has made the child visible, before it runs execve: /proc/<pid>/stat
// then still carries PF_FORKNOEXEC and /proc/<pid>/exe still resolves to the
// parent's inherited image. That pre-exec row is not the child's executed
// identity, but it is not a launch failure either, because the child is owned
// and still running. Each wait iteration re-reads a fresh stat row and requires
// it to match the first row's birth, parent and group, so a PID recycled during
// the wait is refused rather than accepted as the child; no inherited image is
// ever accepted. The bound is executionCapture's captureTimeout (5s), matching
// execproc's launchProofBudget: an image that never execs within it stays
// ErrProcessNotExec (uncertain). A kernel thread or a zombie/dead task that
// still carries PF_FORKNOEXEC cannot exec, so it returns without waiting.
func executionCaptureLinuxRows(ctx context.Context, pid int, stat func(int) ([]string, error), exe func(int) (string, error), boot func() (int64, error), wait func(context.Context) error) (execproc.ProcessIdentity, error) {
	if err := ctx.Err(); err != nil {
		return execproc.ProcessIdentity{}, err
	}
	btime, err := boot()
	if err != nil {
		return execproc.ProcessIdentity{}, &ReadError{PID: pid, Op: "capture boot time", Err: err}
	}
	beforeFields, err := stat(pid)
	if err != nil {
		return execproc.ProcessIdentity{}, &ReadError{PID: pid, Op: "capture stat", Err: err}
	}
	anchor, err := linuxProcessIdentity(pid, beforeFields, btime)
	if err != nil {
		return execproc.ProcessIdentity{}, &ReadError{PID: pid, Op: "capture stat", Err: err}
	}
	for {
		execErr := linuxExecuted(pid, beforeFields)
		if execErr == nil {
			break
		}
		if !errors.Is(execErr, ErrProcessNotExec) {
			return execproc.ProcessIdentity{}, execErr
		}
		if !linuxWaitsForExec(pid, beforeFields) {
			return execproc.ProcessIdentity{}, execErr
		}
		if waitErr := wait(ctx); waitErr != nil {
			return execproc.ProcessIdentity{}, errors.Join(execErr, waitErr)
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return execproc.ProcessIdentity{}, errors.Join(execErr, ctxErr)
		}
		if beforeFields, err = stat(pid); err != nil {
			return execproc.ProcessIdentity{}, &ReadError{PID: pid, Op: "capture stat", Err: err}
		}
		current, err := linuxProcessIdentity(pid, beforeFields, btime)
		if err != nil {
			return execproc.ProcessIdentity{}, &ReadError{PID: pid, Op: "capture stat", Err: err}
		}
		if current.Birth != anchor.Birth || current.ParentPID != anchor.ParentPID || current.Group != anchor.Group {
			return execproc.ProcessIdentity{}, &ReadError{PID: pid, Op: "coherent capture birth", Err: errors.New("kernel identity changed while waiting for exec")}
		}
	}
	before, err := linuxProcessIdentity(pid, beforeFields, btime)
	if err != nil {
		return execproc.ProcessIdentity{}, &ReadError{PID: pid, Op: "capture stat", Err: err}
	}
	_, exeErr := exe(pid)
	afterFields, err := stat(pid)
	if err != nil {
		return execproc.ProcessIdentity{}, &ReadError{PID: pid, Op: "capture stat recheck", Err: errors.Join(exeErr, err)}
	}
	after, err := linuxProcessIdentity(pid, afterFields, btime)
	if err != nil {
		return execproc.ProcessIdentity{}, &ReadError{PID: pid, Op: "capture stat recheck", Err: errors.Join(exeErr, err)}
	}
	if before.Birth != after.Birth || before.ParentPID != after.ParentPID || before.Group != after.Group || (before.Zombie && !after.Zombie) {
		return execproc.ProcessIdentity{}, &ReadError{PID: pid, Op: "coherent capture birth", Err: errors.Join(exeErr, errors.New("kernel identity changed during capture"))}
	}
	if err := linuxExecuted(pid, afterFields); err != nil {
		return execproc.ProcessIdentity{}, err
	}
	if err := ctx.Err(); err != nil {
		return execproc.ProcessIdentity{}, errors.Join(exeErr, err)
	}
	if !after.Zombie && exeErr != nil {
		// PF_EXITING is set when do_exit begins. exit_mm then drops the exe
		// link before exit_notify marks the task Z, so a killed leader can be
		// live with no executable. Wait for Z rather than call it uncertain.
		const linuxExiting = 0x00000004
		if flags, err := strconv.ParseUint(afterFields[6], 10, 64); err != nil || flags&linuxExiting == 0 {
			return execproc.ProcessIdentity{}, &ReadError{PID: pid, Op: "capture executable", Err: exeErr}
		}
		for !after.Zombie {
			if err := wait(ctx); err != nil {
				return execproc.ProcessIdentity{}, &ReadError{PID: pid, Op: "capture exiting leader", Err: errors.Join(exeErr, err)}
			}
			fields, err := stat(pid)
			if err != nil {
				return execproc.ProcessIdentity{}, &ReadError{PID: pid, Op: "capture exiting leader", Err: errors.Join(exeErr, err)}
			}
			current, err := linuxProcessIdentity(pid, fields, btime)
			if err != nil {
				return execproc.ProcessIdentity{}, &ReadError{PID: pid, Op: "capture exiting leader", Err: errors.Join(exeErr, err)}
			}
			if current.Birth != after.Birth || current.ParentPID != after.ParentPID || current.Group != after.Group {
				return execproc.ProcessIdentity{}, &ReadError{PID: pid, Op: "coherent capture birth", Err: errors.Join(exeErr, errors.New("kernel identity changed while the task exited"))}
			}
			after = current
		}
	}
	if after.Zombie {
		if err := validateOwnedExecutionLeader(pid, after); err != nil {
			return execproc.ProcessIdentity{}, errors.Join(err, exeErr)
		}
	}
	return after, nil
}
