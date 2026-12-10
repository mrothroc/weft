//go:build darwin

package procidentity

import (
	"context"
	"errors"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/timefmt"
)

func executionCapture(ctx context.Context, pid int) (execproc.ProcessIdentity, error) {
	return executionCaptureDarwin(ctx, pid, systemDarwinReader(), watchDarwinProcess)
}

func executionCaptureDarwin(ctx context.Context, pid int, reader darwinReader, watch darwinWatch) (execproc.ProcessIdentity, error) {
	ctx, cancel := context.WithTimeout(ctx, captureTimeout)
	defer cancel()
	_, witness, err := captureDarwinEvidence(ctx, pid, reader, watch, waitDarwinState, true)
	if ctx.Err() != nil {
		return execproc.ProcessIdentity{}, errors.Join(err, ctx.Err())
	}
	lifecycle := errors.Is(err, ErrProcessExited) || errors.Is(err, ErrProcessExiting) || errors.Is(err, ErrProcessGone)
	if err != nil && !lifecycle {
		return execproc.ProcessIdentity{}, err
	}
	kp := witness.kp
	if kp == nil || witness.started.IsZero() || int(kp.Proc.P_pid) != pid || kp.Proc.P_flag&darwinEXEC == 0 || kp.Proc.P_stat == darwinSIDL {
		return execproc.ProcessIdentity{}, &ReadError{PID: pid, Op: "execution capture", Err: errors.Join(err, errors.New("missing executed kernel identity"))}
	}
	if lifecycle && (kp.Proc.P_flag&darwinSUGID != 0 || int64(kp.Eproc.Ucred.Uid) != int64(witness.effectiveUID)) {
		return execproc.ProcessIdentity{}, &ReadError{PID: pid, Op: "execution capture", Err: errors.Join(err, errors.New("terminal process is not a verified owned leader"))}
	}
	process := execproc.ProcessIdentity{PID: pid, ParentPID: int(kp.Eproc.Ppid), Group: int(kp.Eproc.Pgid), Birth: timefmt.Format(witness.started), Zombie: kp.Proc.P_stat == darwinSZOMB}
	if lifecycle {
		if err := validateOwnedExecutionLeader(pid, process); err != nil {
			return execproc.ProcessIdentity{}, err
		}
	}
	return process, nil
}
