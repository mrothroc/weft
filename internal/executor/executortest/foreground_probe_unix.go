//go:build unix

package executortest

import (
	"context"
	"errors"
	"os"
	"syscall"

	"wefthq.dev/weft/core/execproc"
)

// WithForegroundProbe supplies a scoped census for fake engines that run their
// children in the foreground and never leave their process group.
func WithForegroundProbe(ctx context.Context) context.Context {
	return execproc.WithProcessIdentityProbe(ctx, foregroundProbe{})
}

type foregroundProbe struct{}

func (foregroundProbe) Capture(_ context.Context, pid int) (execproc.ProcessIdentity, error) {
	return execproc.ProcessIdentity{PID: pid, ParentPID: os.Getpid(), Group: pid, Birth: "foreground-engine-fixture"}, nil
}

func (foregroundProbe) Census(ctx context.Context) ([]execproc.ProcessIdentity, error) {
	scope, ok := execproc.CensusScopeFromContext(ctx)
	leader := scope.Leader
	if !ok || leader.PID <= 1 || leader.PID != leader.Group {
		return nil, errors.New("foreground engine fixture requires an owned process group")
	}
	switch err := syscall.Kill(leader.PID, 0); err {
	case nil:
		return []execproc.ProcessIdentity{leader}, nil
	case syscall.ESRCH:
		if err := syscall.Kill(-leader.Group, 0); err != syscall.ESRCH {
			return nil, errors.New("foreground engine fixture process group still present or unreadable")
		}
		return nil, nil
	default:
		return nil, err
	}
}
