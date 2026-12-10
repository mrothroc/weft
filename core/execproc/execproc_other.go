//go:build !unix

package execproc

import (
	"context"
	"errors"
	"os/exec"
)

// ConfigureCommand is a no-op on platforms without POSIX process groups
// (Windows et al.): exec.CommandContext's default cancel — kill the direct
// child only — applies, and Spec.WaitDelay is the sole guard against
// descendants holding the stdout/stderr pipes open past timeout/cancel.
func ConfigureCommand(cmd *exec.Cmd, policies ...TerminationPolicy) {
	if engineTerminationRequested(policies) {
		configureRunCommand(context.Background(), cmd, EngineTermination)
	}
}

func configureRunCommand(ctx context.Context, cmd *exec.Cmd, policy TerminationPolicy) {
	if engineTerminationRequested([]TerminationPolicy{policy}) {
		registerEngineTermination(ctx, cmd, func(terminationPhase) (bool, error) {
			return false, errors.New("engine process-group termination is unsupported")
		})
	}
}

// ProcessGroupsSupported reports whether descendant cancellation is supported.
func ProcessGroupsSupported() bool { return false }

func killStartedGroup(*exec.Cmd) (bool, error) { return false, nil }
