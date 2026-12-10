//go:build darwin

package procidentity

import (
	"context"
	"errors"
	"golang.org/x/sys/unix"
	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/timefmt"
)

func executionFixtureRow(_ context.Context, pid int) (execproc.ProcessIdentity, error) {
	if pid <= 1 {
		return execproc.ProcessIdentity{}, &ReadError{PID: pid, Op: "fixture identity", Err: errors.New("unsafe fixture pid")}
	}

	kp, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		return execproc.ProcessIdentity{}, goneOrErr(pid, err)
	}
	started, err := darwinStart(pid, kp)
	if err != nil {
		return execproc.ProcessIdentity{}, err
	}
	return execproc.ProcessIdentity{PID: pid, ParentPID: int(kp.Eproc.Ppid), Group: int(kp.Eproc.Pgid), Birth: timefmt.Format(started), Zombie: kp.Proc.P_stat == darwinSZOMB}, nil
}
