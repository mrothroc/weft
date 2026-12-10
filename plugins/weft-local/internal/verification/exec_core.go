package verification

import (
	"bytes"
	"context"
	"os/exec"
	"time"
)

// ExecResult is the neutral outcome of running a single external command via
// RunCommand. It carries the raw execution signals — captured stdout/stderr,
// wall-clock duration, the unmodified command error, and whether the
// per-command context deadline was exceeded — without imposing any
// pass/fail, classification, or precedence policy. Each caller derives its
// own result shape (verification.Evidence vs classified review findings) and
// applies its own error-precedence ordering from these fields.
type ExecResult struct {
	// Stdout and Stderr are the command's captured output streams, kept
	// separate so a caller can either report them independently (Evidence)
	// or combine + truncate them (gate findings).
	Stdout string
	Stderr string

	// Duration is the wall-clock time spent running the command, measured
	// around start and wait.
	Duration time.Duration

	// RunErr is the unmodified error from starting or waiting: nil on a clean
	// exit, *exec.ExitError on a non-zero exit, or another error type for a
	// start failure (e.g. binary not found). Callers inspect this directly
	// to preserve their existing error-precedence semantics.
	RunErr error

	// StartErr is set only when the process could not start.
	StartErr error

	// DeadlineExceeded reports whether the per-command timeout context hit
	// its deadline (context.DeadlineExceeded). Exposed as a discrete field
	// because the two callers check timeout-vs-exit-code in different
	// orders, and the core must not pick one ordering for them.
	DeadlineExceeded bool
}

// ExitCode returns the process exit code when RunErr is an *exec.ExitError,
// and -1 otherwise (clean exit reports 0 because RunErr is nil; a start
// failure or signal-killed process reports the ExitError's own code, which is
// -1 for a signal kill). This mirrors the exit-code extraction both callers
// performed inline before convergence.
func (r ExecResult) ExitCode() int {
	if r.RunErr == nil {
		return 0
	}
	if exitErr, ok := r.RunErr.(*exec.ExitError); ok {
		return exitErr.ExitCode()
	}
	return -1
}

// RunCommand executes name+args in dir under a fresh timeout-bounded context
// derived from ctx, capturing stdout and stderr separately. It is the single
// parameterized command-exec core shared by verification.Runner's behavioral
// checks (flat per-runner timeout, Evidence result shaping) and
// internal/gates/verification.BuildTestGate (adaptive per-call timeout,
// classified findings). The timeout policy and all result interpretation are
// the caller's responsibility — RunCommand only runs the command and reports
// the raw outcome via ExecResult.
//
// The command inherits the caller's environment (os.Environ() by default),
// so a caller's GOCACHE / PATH is honored without RunCommand setting cmd.Env.
func RunCommand(ctx context.Context, dir string, timeout time.Duration, name string, args ...string) ExecResult {
	return RunCommandWithEnv(ctx, dir, timeout, nil, name, args...)
}

// RunCommandWithEnv executes a command with an explicit child environment.
// A nil environment inherits the parent's environment.
func RunCommandWithEnv(ctx context.Context, dir string, timeout time.Duration, env []string, name string, args ...string) ExecResult {
	cmdCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(cmdCtx, name, args...)
	cmd.Dir = dir
	cmd.Env = env

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	start := time.Now()
	startErr := cmd.Start()
	err := startErr
	if startErr == nil {
		err = cmd.Wait()
	}
	duration := time.Since(start)

	return ExecResult{
		Stdout:           stdout.String(),
		Stderr:           stderr.String(),
		Duration:         duration,
		RunErr:           err,
		StartErr:         startErr,
		DeadlineExceeded: cmdCtx.Err() == context.DeadlineExceeded,
	}
}
