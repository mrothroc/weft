//go:build darwin || linux

package adhoctest

import (
	"context"
	"errors"
	"syscall"

	"wefthq.dev/weft/core/execproc"
)

// SnapshotDrainProbe observes the fixture leader for tests of workspace disposition.
type SnapshotDrainProbe struct{}

func (SnapshotDrainProbe) Capture(_ context.Context, pid int) (execproc.ProcessIdentity, error) {
	return execproc.ProcessIdentity{PID: pid, Group: pid, Birth: "snapshot fixture"}, nil
}

func (SnapshotDrainProbe) Census(ctx context.Context) ([]execproc.ProcessIdentity, error) {
	scope, ok := execproc.CensusScopeFromContext(ctx)
	if !ok {
		return nil, errors.New("fixture census lacks leader")
	}
	err := syscall.Kill(scope.Leader.PID, 0)
	if errors.Is(err, syscall.ESRCH) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return []execproc.ProcessIdentity{scope.Leader}, nil
}
