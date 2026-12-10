package execproc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"time"
)

const (
	// StdioWaitDelay is the WaitDelay backstop for the stdio executor's
	// subprocess. It is deliberately tighter than CLIWaitDelay because the
	// stdio executor's read-loop/channel-close latency on context cancel is
	// bounded by WaitDelay plus pipe drain, and daemon consumers/tests keep
	// tight post-cancel deadlines.
	StdioWaitDelay = 3 * time.Second

	// CLIWaitDelay is the WaitDelay backstop for CLI-engine subprocesses
	// launched via cliexec. It is longer than StdioWaitDelay because CLI
	// engines such as claude/codex can briefly leave helper grandchildren
	// holding output pipes after the parent exits.
	CLIWaitDelay = 5 * time.Second
)

// TimeoutSource arms a timeout for a positive duration. A receive (including
// channel closure) expires it; a nil channel never fires. The source must return
// promptly and owns any resources it allocates.
type TimeoutSource func(time.Duration) <-chan struct{}

// TimeoutArm names the consumer of a test timer independently of its duration.
type TimeoutArm struct {
	Owner    string
	Instance string
	Duration time.Duration
}

// OwnedTimeoutSource arms a timer for one explicitly identified owner.
type OwnedTimeoutSource func(TimeoutArm) <-chan struct{}

// Spec describes a subprocess invocation.
//
// On Unix the child is started in its own process group, and Timeout expiry
// or context cancellation stops the entire group using TerminationPolicy.
type Spec struct {
	// TerminationPolicy is opt-in; zero preserves immediate cancellation.
	TerminationPolicy TerminationPolicy
	Binary            string
	Args              []string
	Stdin             io.Reader
	Dir               string
	// Timeout bounds the subprocess. On expiry (or parent-context cancel),
	// Unix cancellation stops the entire process group. The default sends
	// SIGKILL immediately; EngineTermination sends TERM, waits its bounded
	// grace, then sends KILL. On non-Unix platforms the default kills only
	// the direct child; EngineTermination is refused before launch.
	Timeout time.Duration
	// TimeoutSource replaces the real deadline timer when Timeout is positive.
	// Nil retains context.WithTimeout and its wall-clock deadline.
	TimeoutSource TimeoutSource
	// WaitDelay bounds how long Run waits for the I/O pipes to close after
	// the process exits or the context is cancelled (see exec.Cmd.WaitDelay;
	// zero means wait indefinitely). The Unix group kill makes this rarely
	// needed, but it remains the only backstop for descendants that escape
	// the process group (setsid/double-fork daemons) and for non-Unix
	// platforms — timing-sensitive callers should still set it.
	WaitDelay time.Duration
	Env       []string
	// ReplaceEnv makes Env the complete child environment instead of an
	// overlay on os.Environ. Callers that execute repository-declared build
	// tooling use this to provide a small, stable environment without leaking
	// credentials or host-specific settings into the child.
	ReplaceEnv      bool
	MaxCaptureBytes int64
	StdoutTee       io.Writer
	StderrTee       io.Writer
	// StdoutTransform, when non-nil, replaces the default
	// capture-plus-tee stdout sink. It is handed the capture writer and the
	// live tee writer (tee is nil when Spec.StdoutTee is nil) and returns the
	// io.Writer used as cmd.Stdout. This lets a caller route different bytes to
	// capture vs. the live tee — e.g. forward incremental decoded text to the
	// tee while writing only the canonical final text to capture. When nil, the
	// default MultiWriter(capture, tee) sink is used and behavior is unchanged.
	StdoutTransform func(capture, tee io.Writer) io.Writer
	// StderrFilter optionally sanitizes stderr before capture and live routing.
	// Its Close flushes pending sanitized bytes after the copier has joined.
	StderrFilter func(io.Writer) io.WriteCloser
}

// Class is the high-level outcome of a subprocess invocation.
type Class int

const (
	Success Class = iota
	ExitError
	Timeout
	Cancelled
	StartError
)

// Result contains the subprocess outcome and captured streams.
type Result struct {
	Class           Class
	ExitCode        int
	Stdout          string
	Stderr          string
	StdoutTruncated bool
	StderrTruncated bool
	// StderrComplete requires observed stderr EOF and successful sink delivery.
	// It is independent of truncation, process status and drain evidence.
	StderrComplete bool
	Duration       time.Duration
	Err            error
}

// Run executes spec and classifies the result.
func Run(ctx context.Context, spec Spec) Result {
	if ctx == nil {
		ctx = context.Background()
	}

	runCtx := ctx
	var cancel context.CancelFunc
	if spec.Timeout > 0 {
		runCtx, cancel = TimeoutContext(ctx, spec.Timeout, spec.TimeoutSource)
		defer cancel()
	}

	args := append([]string(nil), spec.Args...)
	cmd := exec.CommandContext(runCtx, spec.Binary, args...)
	configureRunCommand(runCtx, cmd, spec.TerminationPolicy)
	cmd.Stdin = spec.Stdin
	cmd.Dir = spec.Dir
	cmd.WaitDelay = spec.WaitDelay
	if spec.ReplaceEnv {
		cmd.Env = append([]string{}, spec.Env...)
	} else if len(spec.Env) > 0 {
		cmd.Env = append(os.Environ(), spec.Env...)
	}

	stdoutCapture := newCaptureWriter(spec.MaxCaptureBytes)
	stderrCapture := NewCapture(spec.MaxCaptureBytes, spec.StderrTee)

	// Default stdout sink: capture plus the live tee (if any). A
	// StdoutTransform replaces this with its own writer, which is handed the
	// capture and tee writers separately so it can route different bytes to
	// each (e.g. live decoded text to the tee, canonical final text to
	// capture). A nil-returning transform falls back to the default sink.
	cmd.Stdout = io.Writer(stdoutCapture)
	if spec.StdoutTee != nil {
		cmd.Stdout = io.MultiWriter(stdoutCapture, spec.StdoutTee)
	}
	if spec.StdoutTransform != nil {
		if transformed := spec.StdoutTransform(stdoutCapture, spec.StdoutTee); transformed != nil {
			cmd.Stdout = transformed
		}
	}
	var stderrFilter io.WriteCloser
	if spec.StderrFilter != nil {
		stderrFilter = spec.StderrFilter(stderrCapture.writer())
		stderrCapture.sink = stderrFilter
	}
	cmd.Stderr = stderrCapture

	start := time.Now()
	if err := StartObserved(runCtx, cmd); err != nil {
		return Result{
			Class:    StartError,
			ExitCode: -1,
			Duration: time.Since(start),
			Err:      err,
		}
	}

	err := WaitObserved(runCtx, cmd)
	// cmd.Wait has returned, so the stdout copy goroutine has finished and no
	// further Write calls will race this Close. A transform that buffers output
	// (e.g. the Claude stream-json decoder, which holds the canonical final text
	// until end-of-stream) flushes to the capture writer here, before the result
	// is read. A non-Closer stdout writer is a no-op.
	if closer, ok := cmd.Stdout.(io.Closer); ok {
		_ = closer.Close()
	}
	var stderrErr error
	if stderrFilter != nil {
		stderrErr = stderrFilter.Close()
		if err == nil {
			err = stderrErr
		}
	}
	result := classifyResult(ctx, runCtx, spec.Timeout, time.Since(start), stdoutCapture, &stderrCapture.buffer, err)
	result.StderrComplete = stderrCapture.Complete() && stderrErr == nil
	return result
}

type timeoutSourceKey struct{}
type ownedTimeoutSourceKey struct{}

type ownedTimeoutSource struct {
	arm    OwnedTimeoutSource
	owners map[string]bool
}

// WithTimeoutSource supplies a context-scoped timer source for deterministic
// execution tests. Without it, execution uses real deadlines as usual.
func WithTimeoutSource(ctx context.Context, source TimeoutSource, owned ...OwnedTimeoutSource) context.Context {
	if len(owned) > 1 {
		panic("execproc: multiple owned timeout sources")
	}
	ctx = context.WithValue(ctx, timeoutSourceKey{}, source)
	if len(owned) == 1 {
		ctx = context.WithValue(ctx, ownedTimeoutSourceKey{}, ownedTimeoutSource{arm: owned[0]})
	}
	return ctx
}

// TimeoutSourceFromContext returns the legacy duration source without an owner,
// or the strict source bound to the named owner. An owned read never falls back
// to the legacy callback.
func TimeoutSourceFromContext(ctx context.Context, owner ...string) TimeoutSource {
	if len(owner) == 0 {
		source, _ := ctx.Value(timeoutSourceKey{}).(TimeoutSource)
		return source
	}
	if len(owner) > 2 || owner[0] == "" {
		panic("execproc: expected one timeout owner and optional instance")
	}
	source, _ := ctx.Value(ownedTimeoutSourceKey{}).(ownedTimeoutSource)
	if source.arm == nil || source.owners != nil && !source.owners[owner[0]] {
		return nil
	}
	arm := TimeoutArm{Owner: owner[0]}
	if len(owner) == 2 {
		arm.Instance = owner[1]
	}
	return func(d time.Duration) <-chan struct{} {
		request := arm
		request.Duration = d
		return source.arm(request)
	}
}

// OwnedTimeoutSourceContext carries the allowed test timer owners onto a
// separately selected base. It transfers no other source context values.
func OwnedTimeoutSourceContext(base, from context.Context, owners ...string) context.Context {
	source, _ := from.Value(ownedTimeoutSourceKey{}).(ownedTimeoutSource)
	if source.arm == nil {
		return base
	}
	allowed := make(map[string]bool, len(owners))
	for _, owner := range owners {
		if source.owners == nil || source.owners[owner] {
			allowed[owner] = true
		}
	}
	return context.WithValue(base, ownedTimeoutSourceKey{}, ownedTimeoutSource{arm: source.arm, owners: allowed})
}

// TimeoutContext keeps injected expiry on the same context-error and teardown
// path as the real deadline. Parent cancellation retains its original cause.
func TimeoutContext(ctx context.Context, timeout time.Duration, source TimeoutSource) (context.Context, context.CancelFunc) {
	if source == nil {
		source = TimeoutSourceFromContext(ctx)
	}
	if source == nil {
		return context.WithTimeout(ctx, timeout)
	}
	child, cancel := context.WithCancelCause(ctx)
	fired := source(timeout)
	joined := make(chan struct{})
	go func() {
		defer close(joined)
		select {
		case <-fired:
			cancel(context.DeadlineExceeded)
		case <-child.Done():
		}
	}()
	return timeoutCauseContext{child}, func() { cancel(context.Canceled); <-joined }
}

// DeadlineContext is TimeoutContext for an absolute deadline. Without a source
// it keeps that exact deadline. A source is armed only for time remaining; an
// elapsed deadline expires on the real path instead.
func DeadlineContext(ctx context.Context, deadline time.Time, source TimeoutSource) (context.Context, context.CancelFunc) {
	if source == nil {
		source = TimeoutSourceFromContext(ctx)
	}
	if remaining := time.Until(deadline); source != nil && remaining > 0 {
		return TimeoutContext(ctx, remaining, source)
	}
	return context.WithDeadline(ctx, deadline)
}

type timeoutCauseContext struct{ context.Context }

func (c timeoutCauseContext) Err() error {
	if err := c.Context.Err(); err != nil {
		if context.Cause(c.Context) == context.DeadlineExceeded {
			return context.DeadlineExceeded
		}
		return err
	}
	return nil
}

func classifyResult(
	ctx context.Context,
	runCtx context.Context,
	timeout time.Duration,
	duration time.Duration,
	stdoutCapture, stderrCapture *captureWriter,
	err error,
) Result {
	result := Result{
		Class:           Success,
		ExitCode:        0,
		Stdout:          stdoutCapture.String(),
		Stderr:          stderrCapture.String(),
		StdoutTruncated: stdoutCapture.Truncated(),
		StderrTruncated: stderrCapture.Truncated(),
		Duration:        duration,
		Err:             err,
	}

	if err == nil {
		result.Err = nil
		return result
	}

	if timeout > 0 && runCtx.Err() == context.DeadlineExceeded && ctx.Err() == nil {
		result.Class = Timeout
		result.ExitCode = exitCode(err)
		result.Err = fmt.Errorf("%w: %w", context.DeadlineExceeded, err)
		return result
	}

	if ctx.Err() != nil {
		result.Class = Cancelled
		result.ExitCode = exitCode(err)
		result.Err = &contextWaitError{cause: contextErr(ctx), wait: err}
		return result
	}

	var observation *ProcessObservationError
	if errors.Is(err, exec.ErrWaitDelay) && !errors.As(err, &observation) {
		result.Class = Success
		result.ExitCode = 0
		result.Err = exec.ErrWaitDelay
		return result
	}

	result.Class = ExitError
	result.ExitCode = exitCode(err)
	return result
}

func exitCode(err error) int {
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode()
	}
	return -1
}

func contextErr(ctx context.Context) error {
	if err := context.Cause(ctx); err != nil {
		return err
	}
	return ctx.Err()
}

// contextWaitError preserves the cancellation's existing rendering and the
// trusted typed wait cause independently of that rendering.
type contextWaitError struct{ cause, wait error }

func (e *contextWaitError) Error() string   { return e.cause.Error() }
func (e *contextWaitError) Unwrap() []error { return []error{e.cause, e.wait} }
