package executor

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"wefthq.dev/weft/core/execproc"
)

const fleetGitCaptureBytes = 64 << 10

// run uses the shared observed launch and join boundary. The fleet supervisor
// supplies the native probe and durable observer when running a real lease.
func (a *FleetGitAdapter) run(ctx context.Context, dir, objects string, timeout time.Duration, args ...string) execproc.Result {
	if err := fleetGitAuthority(ctx); err != nil {
		return execproc.Result{Class: execproc.Cancelled, Err: err}
	}
	hasProbe := execproc.HasProcessIdentityProbe(ctx)
	if drain := AttemptDrainFromContext(ctx); drain != nil && hasProbe && !execproc.HasProcessEvidenceCollector(ctx) {
		ctx = execproc.WithProcessEvidenceCollector(ctx, drain)
	}
	policy := execproc.ImmediateTermination
	// Give Git helpers time to reap their children on Linux. On Darwin the
	// cooperative path needs a census to resolve signals to a zombie-only group.
	if runtime.GOOS == "linux" || (hasProbe && (execproc.HasProcessObserver(ctx) || execproc.HasProcessEvidenceCollector(ctx))) {
		policy = execproc.EngineTermination
	}
	env := fleetGitEnvironment(objects)
	return execproc.Run(ctx, execproc.Spec{
		Binary: a.git, Dir: dir, Env: env, ReplaceEnv: true,
		Args:    args,
		Timeout: timeout, WaitDelay: execproc.CLIWaitDelay, MaxCaptureBytes: fleetGitCaptureBytes,
		TerminationPolicy: policy,
	})
}

func fleetGitEnvironment(objects string) []string {
	inherited := os.Environ()
	env := make([]string, 0, len(inherited))
	for _, entry := range inherited {
		if !strings.HasPrefix(entry, "GIT_") && !strings.HasPrefix(entry, "SSH_ASKPASS") && !strings.HasPrefix(entry, "LC_ALL=") {
			env = append(env, entry)
		}
	}
	env = append(env, "LC_ALL=C", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull,
		"GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=/usr/bin/false", "SSH_ASKPASS=/usr/bin/false",
		"GIT_ALLOW_PROTOCOL=file:ssh",
		"GIT_SSH_COMMAND=ssh -oBatchMode=yes -oStrictHostKeyChecking=yes -oForwardAgent=no -oClearAllForwardings=yes")
	if objects != "" {
		env = append(env, "GIT_OBJECT_DIRECTORY="+objects)
	}
	return localOnlyGitEnv(env)
}

func fleetGitCommandOK(result execproc.Result) bool {
	return result.Err == nil && !result.StdoutTruncated && !result.StderrTruncated
}

func fleetGitRetryable(result execproc.Result) bool {
	return !fleetGitProcessUncertain(result.Err) &&
		(result.Class == execproc.Timeout || (result.Class == execproc.ExitError && classifyEffectAdvertisement(result.Stderr) == effectNetwork))
}

func fleetGitPlainExit(result execproc.Result, code int) bool {
	return result.Class == execproc.ExitError && result.ExitCode == code &&
		!result.StdoutTruncated && !result.StderrTruncated && !fleetGitProcessUncertain(result.Err)
}

func fleetGitProcessUncertain(err error) bool {
	var observation *execproc.ProcessObservationError
	return errors.As(err, &observation) || errors.Is(err, exec.ErrWaitDelay)
}

type fleetGitOperation struct {
	parent context.Context
	ctx    context.Context
}

func (a *FleetGitAdapter) operation(parent context.Context) (fleetGitOperation, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(parent, a.config.Transfer.OperationTimeout)
	return fleetGitOperation{parent: parent, ctx: ctx}, cancel
}

func (op fleetGitOperation) failure(code, phase string, cause error) error {
	if err := fleetGitAuthority(op.parent); err != nil {
		return err
	}
	// An ambiguous publication remains ambiguous even when its verification
	// exhausted the operation budget.
	if code != FleetGitPushUnconfirmed && (errors.Is(op.ctx.Err(), context.DeadlineExceeded) || errors.Is(cause, context.DeadlineExceeded)) {
		code = FleetGitTransferTimeout
	}
	return &FleetGitError{Code: code, Phase: phase, cause: cause}
}

func (op fleetGitOperation) backoff(delay time.Duration) error {
	if err := op.ctx.Err(); err != nil {
		return err
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-op.ctx.Done():
		return op.ctx.Err()
	case <-timer.C:
		return op.ctx.Err()
	}
}

func (a *FleetGitAdapter) read(ctx context.Context, repo string, args ...string) (string, error) {
	args = append([]string{"-c", "core.hooksPath=" + os.DevNull, "-c", "core.fsmonitor=false"}, args...)
	result := a.run(ctx, repo, "", a.config.Transfer.VerifyTimeout, args...)
	if err := fleetGitAuthority(ctx); err != nil {
		return "", err
	}
	if !fleetGitCommandOK(result) {
		return "", &FleetGitError{Code: FleetGitVerifyFailed, Phase: "verify", cause: result.Err}
	}
	return strings.TrimSpace(result.Stdout), nil
}
