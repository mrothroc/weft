package codex

import (
	"context"
	"os"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/cliexec"
)

// codexLoginStatusArgs is the exact probe argv. It must never carry a prompt or
// an execution subcommand: `login status` only reads local credential state.
var codexLoginStatusArgs = []string{"login", "status"}

// codexProbeCaptureBytes bounds the probe output. The status line is short, so a
// larger capture would only widen the parsing surface.
const codexProbeCaptureBytes = 4096

// ProbeReadiness runs `codex login status` against the adapter's configured
// binary with its configured environment allowlist. It only reads local
// credential state and never starts a model turn.
// Exit 0 is Ready, exit 1 is Unavailable, and every other exit, timeout or
// launch error is Unknown so dispatch proceeds. The context deadline (the
// preflight's DefaultReadinessProbeTimeout, or a shorter configured one) bounds
// the wait.
func (e *CodexExecutor) ProbeReadiness(ctx context.Context) (executor.Readiness, error) {
	return probeCodexLoginStatus(ctx, e.config.BinaryPath, e.config.EnvAllowlist)
}

// ProbeReadiness lets the codex native-session shape carry the probe too: the
// ad hoc engine factory builds sessionExecutor through CreateForExecution, so
// whichever shape the host builds is probed.
func (e *sessionExecutor) ProbeReadiness(ctx context.Context) (executor.Readiness, error) {
	return probeCodexLoginStatus(ctx, e.binary, e.cfg.EnvAllowlist)
}

func probeCodexLoginStatus(ctx context.Context, binary string, allowlist []string) (executor.Readiness, error) {
	env, err := cliexec.ProbeEnv(os.Environ(), "codex", allowlist)
	if err != nil {
		return executor.ReadinessUnknown, err
	}
	result := execproc.Run(execproc.WithoutValues(ctx), execproc.Spec{
		Binary:          binary,
		Args:            codexLoginStatusArgs,
		Env:             env,
		ReplaceEnv:      true,
		Timeout:         executor.DefaultReadinessProbeTimeout,
		WaitDelay:       100 * time.Millisecond,
		MaxCaptureBytes: codexProbeCaptureBytes,
	})
	switch {
	case result.Class == execproc.Success && result.Err == nil:
		return executor.ReadinessReady, nil
	case result.Class == execproc.ExitError && result.ExitCode == 1:
		return executor.ReadinessUnavailable, nil
	default:
		return executor.ReadinessUnknown, nil
	}
}

var (
	_ executor.ReadinessProbe = (*CodexExecutor)(nil)
	_ executor.ReadinessProbe = (*sessionExecutor)(nil)
)
