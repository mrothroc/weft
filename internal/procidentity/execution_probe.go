package procidentity

import (
	"context"
	"errors"
	"os"

	"wefthq.dev/weft/core/execproc"
)

// ExecutionProbe adapts the shared lifecycle capture and kernel topology reader to
// core's evidence port. Census is birth/topology evidence, not an exec verdict.
type ExecutionProbe struct{}

var _ execproc.ProcessIdentityProbe = ExecutionProbe{}
var _ execproc.ProcessIdentitySignaller = ExecutionProbe{}

// SignalOwned requests an instance-bound stop. Only a later census can prove
// disappearance; unsupported native operations never fall back to a PID kill.
func (ExecutionProbe) SignalOwned(ctx context.Context, id execproc.ProcessIdentity) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if id.PID <= 1 || id.PID > 1<<31-1 || id.Birth == "" {
		return &ReadError{PID: id.PID, Op: "signal identity", Err: ErrProcessUnverifiable}
	}
	return executionSignal(ctx, id)
}

func WithExecutionProbe(ctx context.Context) context.Context {
	if !execproc.HasProcessObserver(ctx) || execproc.HasProcessIdentityProbe(ctx) {
		return ctx
	}
	return execproc.WithProcessIdentityProbe(ctx, ExecutionProbe{})
}
func (ExecutionProbe) Capture(ctx context.Context, pid int) (execproc.ProcessIdentity, error) {
	return executionCapture(ctx, pid)
}

func (ExecutionProbe) Census(ctx context.Context) ([]execproc.ProcessIdentity, error) {
	return executionCensus(ctx)
}

func validateOwnedExecutionLeader(pid int, process execproc.ProcessIdentity) error {
	if pid <= 1 || process.PID != pid || process.Birth == "" || process.ParentPID != os.Getpid() || process.Group != pid {
		return &ReadError{PID: pid, Op: "execution capture", Err: errors.New("terminal process is not a verified owned leader")}
	}
	return nil
}
