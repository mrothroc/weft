package stdio

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"time"
	coreexecutor "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/redaction"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/cliexec"
	"wefthq.dev/weft/internal/worker/logsink"
)

// StdioExecutor implements executor.Executor by spawning a configured binary
// and communicating over stdin/stdout using line-delimited JSON.
type StdioExecutor struct {
	timeout      time.Duration
	binaryPath   string
	args         []string
	envAllowlist []string
}

// Compile-time check.
var _ executor.Executor = (*StdioExecutor)(nil)

// NewStdioExecutor creates a StdioExecutor that will spawn the given binary.
func NewStdioExecutor(binaryPath string, args ...string) *StdioExecutor {
	return &StdioExecutor{binaryPath: binaryPath, args: args}
}

// NewFactory returns an AdapterFactory that creates StdioExecutors.
// The binary to spawn comes from cfg.BinaryPath (with cfg.Args as extra
// arguments). Model carries an AI model name, not a path, so it is not used
// here.
//
// Deprecated compatibility shim: if BinaryPath is empty but Model is set, the
// factory falls back to treating Model as the binary path and logs a warning.
// This preserves the pre-BinaryPath behavior during the deprecation window;
// new configuration must use BinaryPath. The fallback is rejected by the
// Model-as-binary lint rule for any new call site.
func NewFactory() executor.AdapterFactory {
	return func(cfg executor.ExecutorConfig) (executor.Executor, error) {
		binaryPath := cfg.BinaryPath
		args := cfg.Args
		if binaryPath == "" {
			if legacy := deprecatedModelAsBinary(cfg); legacy != "" {
				binaryPath = legacy
			}
		}
		if binaryPath == "" {
			return nil, fmt.Errorf("stdio adapter requires BinaryPath")
		}
		adapter := NewStdioExecutor(binaryPath, args...)
		adapter.timeout = cfg.ExecutionTimeout
		adapter.envAllowlist = cfg.EnvAllowlist
		return adapter, nil
	}
}

// deprecatedModelAsBinary implements the backward-compat fallback: when no
// BinaryPath is configured, the AI-model field was historically (mis)used as
// the binary path. Isolated here, behind an explicit deprecation warning, so
// the leak is contained to one auditable spot during the deprecation window.
func deprecatedModelAsBinary(cfg executor.ExecutorConfig) string {
	model := cfg.Model // weft:allow-wire-detail deprecated Model-as-binary compat shim
	if model == "" {
		return ""
	}
	slog.Warn("stdio adapter: BinaryPath empty, falling back to Model as binary path (deprecated; set BinaryPath instead)",
		"executor", cfg.Name, "model", cliexec.NewDiagnostic("stdio", model).Identity)
	return model
}

// Execute spawns the executor binary, writes the hydrated quest as a JSON
// execute request to stdin, and reads line-delimited JSON events from stdout.
// The returned channel is closed when the process exits or the context is cancelled.
//
// The workspace argument, when non-empty, becomes the subprocess working
// directory so any file system work the binary performs lands in the lease's
// workspace rather than the daemon's inherited cwd.
func (s *StdioExecutor) Execute(ctx context.Context, workspace string, quest *executor.Quest) (<-chan executor.Event, error) {
	release := func() {}
	if _, owned := coreexecutor.ExecutionAttemptTimeout(ctx); !owned && s.timeout > 0 {
		ctx, release = coreexecutor.ExecutionAttemptContext(ctx, s.timeout)
	}
	handedOff := false
	defer func() {
		if !handedOff {
			release()
		}
	}()
	ctx = cliexec.WithExecutionProcessEvidence(ctx)
	if cause := ctx.Err(); cause != nil {
		return nil, execproc.RecordNotStarted(ctx, cause)
	}
	questJSON, err := json.Marshal(cliexec.QuestWithFeedbackData(quest))
	if err != nil {
		return nil, fmt.Errorf("marshaling quest: %w", err)
	}

	reqMsg := executor.ExecuteRequest{
		Action: executor.ActionExecute,
		TaskID: quest.Task.ID,
		Quest:  questJSON,
	}
	reqLine, err := json.Marshal(reqMsg)
	if err != nil {
		return nil, fmt.Errorf("marshaling execute request: %w", err)
	}

	inherited := os.Environ()
	prepared, err := cliexec.PrepareEngineLaunch(ctx, cliexec.Invocation{
		AdapterKind: "stdio", Dir: workspace, EnvAllowlist: s.envAllowlist,
		TaskToken: quest.Credentials.TaskToken,
	}, inherited, time.Now())
	if err != nil {
		if cause := ctx.Err(); cause != nil {
			return nil, execproc.RecordNotStarted(ctx, cause)
		}
		return nil, err
	}
	var startErr error
	defer func() {
		if !handedOff {
			prepared.Close(ctx, false, startErr)
		}
	}()
	if _, err := redaction.Environment(append(inherited, prepared.Env...)); err != nil {
		return nil, err
	}
	diagnostic := cliexec.NewDiagnostic("stdio", s.binaryPath)
	cmd := exec.CommandContext(ctx, s.binaryPath, s.args...)
	execproc.ConfigureCommand(cmd, execproc.EngineTermination)
	cmd.Dir = prepared.Dir
	cmd.Env = prepared.Env
	cmd.WaitDelay = execproc.StdioWaitDelay

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("creating stdin pipe: %w", err)
	}

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("creating stdout pipe: %w", err)
	}

	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, fmt.Errorf("creating stderr pipe: %w", err)
	}

	// Raw child/descendant bytes are sanitized at their source. The collector
	// receives this owned stream as exact because its payload is already safe.
	stderrCapture, captureErr := logsink.OpenOwnedCapture("engine.stderr")
	if captureErr != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		_ = stderr.Close()
		return nil, captureErr
	}
	defer func() {
		if !handedOff && stderrCapture != nil {
			_ = stderrCapture.Close()
		}
	}()
	if startErr = execproc.StartObserved(ctx, cmd); startErr != nil {
		return nil, fmt.Errorf("starting executor binary %q: %w", diagnostic.Identity, diagnostic.Error(startErr))
	}

	// Write the execute request then close stdin.
	stdinDone := make(chan struct{})
	go func() {
		defer close(stdinDone)
		defer func() { _ = stdin.Close() }()
		_, _ = stdin.Write(append(reqLine, '\n'))
	}()

	// Drain stderr through the shared sanitizer before decorating failures.
	// The retained diagnostic is bounded; bytes beyond it still drain to EOF.
	var stderrBuf []byte
	stderrDone := make(chan struct{})
	go func() {
		if stderrCapture != nil {
			stderrBuf = drainStderr(stderr, s.binaryPath, quest.Task.ID, stderrCapture)
			if err := stderrCapture.Close(); err != nil {
				logsink.FailCapture()
			}
		} else {
			stderrBuf = drainStderr(stderr, s.binaryPath, quest.Task.ID)
		}
		close(stderrDone)
	}()

	// On context cancellation we want the stdout reader to unblock
	// immediately so the event channel can close. exec.CommandContext
	// already kills the subprocess, but its StdoutPipe is only closed
	// when cmd.Wait returns — and Wait must not be called until the
	// pipe is fully read. To break the cycle, watch ctx and explicitly
	// close stdout when ctx is done: that unblocks the reader,
	// the read loop exits, and the reader goroutine can finally call
	// Wait. Without this hop, a hung executor pins the channel close
	// behind cmd.WaitDelay (execproc.StdioWaitDelay) plus pipe drain,
	// exceeding tight post-cancel deadlines in tests and consumers.
	stdoutClosed := make(chan struct{})
	watcherDone := make(chan struct{})
	go func() {
		defer close(watcherDone)
		select {
		case <-ctx.Done():
			_ = stdout.Close()
			_ = stderr.Close()
			_ = stdin.Close()
		case <-stdoutClosed:
		}
	}()

	ch := make(chan executor.Event, 16)
	handedOff = true
	finishDrain := coreexecutor.TrackEngineDrain(ctx)
	go func() {
		defer finishDrain()
		defer release()
		defer close(ch)
		var waitErr error
		defer func() { prepared.Close(ctx, true, waitErr) }()
		defer func() { <-stdinDone; <-watcherDone }()
		reader := transport.NewReader(stdout)
		var readErr error

		cancelled := false
		// discarding is set after a task_id mismatch: the one terminal
		// FailedEvent has been sent, and the rest of stdout is drained line by
		// line so a still-writing engine can finish, with no further event.
		discarding := false
		for {
			line, err := reader.ReadFrame()
			var size *transport.FrameSizeError
			if errors.As(err, &size) {
				if discarding {
					continue
				}
				reason := fmt.Sprintf("stdout frame rejected (%s): %v", size.ErrorCode(), size)
				slog.Error("stdio executor: stdout frame rejected",
					"binary", diagnostic.Identity, "task_id", quest.Task.ID,
					"code", size.ErrorCode(), "error", diagnostic.Error(size),
				)
				select {
				case ch <- executor.FailedEvent{
					Action: executor.ActionFailed, TaskID: quest.Task.ID,
					Err: size, Reason: reason, AttemptCount: 1,
				}:
					continue
				case <-ctx.Done():
					cancelled = true
				}
				break
			}
			if err != nil {
				if !errors.Is(err, io.EOF) && ctx.Err() == nil {
					readErr = err
					slog.Error("stdio executor: stdout read failed",
						"binary", diagnostic.Identity, "task_id", quest.Task.ID,
						"error", diagnostic.Error(err),
					)
				}
				break
			}
			if discarding {
				continue
			}

			event, err := parseAndValidate(line, quest.Task.ID)
			if err != nil {
				var mismatch *taskIDMismatchError
				if errors.As(err, &mismatch) {
					// A task_id mismatch is terminal: accepting the event would
					// attribute another task's output to this run. Surface one
					// synthetic FailedEvent naming both IDs, then keep draining
					// stdout so the engine is not left blocked on a full pipe.
					select {
					case ch <- executor.FailedEvent{
						Action:       executor.ActionFailed,
						TaskID:       quest.Task.ID,
						Reason:       fmt.Sprintf("executor event task_id mismatch: %v", err),
						AttemptCount: 1,
					}:
					case <-ctx.Done():
						cancelled = true
					}
					if cancelled {
						break
					}
					discarding = true
					continue
				}
				// Protocol violation — skip line.
				continue
			}
			if event == nil {
				continue
			}

			select {
			case ch <- event:
			case <-ctx.Done():
				cancelled = true
			}
			if cancelled {
				break
			}
		}

		// Release the pipe on a terminal read failure so the child cannot
		// remain blocked writing stdout while we wait for stderr and exit.
		_ = stdout.Close()

		// Signal the ctx-watcher that we're no longer reading stdout —
		// it can stop racing to close the pipe. Safe to call after the
		// reader has finished even if the watcher already closed stdout.
		close(stdoutClosed)

		// Trusted process evidence is delivered before stream closure even when
		// cancellation suppresses public events. Reaping is never detached.

		if cancelled || ctx.Err() != nil {
			_ = stderr.Close()
			_ = stdin.Close()
			<-stderrDone
			waitErr = execproc.WaitObserved(ctx, cmd)
			return
		}

		// Apply the existing os/exec WaitDelay pipe backstop now that stdout
		// has ended, before Wait can run. WaitObserved's post-join census
		// establishes process drain and reports PROCESS_DRAIN_UNCONFIRMED to
		// the attempt-drain collector if a descendant is still live. Pipe
		// closure is not process evidence.
		if awaitStderrDrain(ctx, stderrDone, stderr, execproc.StdioWaitDelay) {
			slog.Warn("stdio executor: stderr stayed open past the stdio wait delay or until cancellation and was closed unread",
				"binary", diagnostic.Identity, "task_id", quest.Task.ID)
		}
		waitErr = execproc.WaitObserved(ctx, cmd)
		if discarding {
			// A mismatch already produced the one terminal event; this run
			// emits neither a waitFailure nor a stdout read failure.
			return
		}
		if failure := waitFailure(waitErr, quest.Task.ID, string(stderrBuf)); failure != nil {
			select {
			case ch <- *failure:
			case <-ctx.Done():
			}
			return
		}

		if readErr != nil {
			select {
			case ch <- executor.FailedEvent{
				Action:       executor.ActionFailed,
				TaskID:       quest.Task.ID,
				Reason:       fmt.Sprintf("stdout read failed: %v: %s", diagnostic.Error(readErr), string(stderrBuf)),
				AttemptCount: 1,
			}:
			case <-ctx.Done():
			}
		}
	}()

	return ch, nil
}

// awaitStderrDrain waits for the stderr drain to finish, bounded by ctx and by
// bound (the stdio wait delay). On cancellation or expiry it closes the read
// end so the drain's Read returns, waits for the drain, and reports true. It
// proves nothing about processes: WaitObserved's census does that.
func awaitStderrDrain(ctx context.Context, done <-chan struct{}, stderr io.Closer, bound time.Duration) (closedEarly bool) {
	timer := time.NewTimer(bound)
	select {
	case <-done:
		timer.Stop()
		return false
	case <-ctx.Done():
	case <-timer.C:
	}
	timer.Stop()
	_ = stderr.Close()
	<-done
	return true
}

// waitFailure translates a normal-path process wait result into a stream event.
func waitFailure(err error, taskID, stderr string) *executor.FailedEvent {
	if err == nil {
		return nil
	}
	var exitErr *exec.ExitError
	reason := ""
	if errors.As(err, &exitErr) {
		reason = fmt.Sprintf("executor exited with code %d: %s", exitErr.ExitCode(), stderr)
	} else if errors.Is(err, exec.ErrWaitDelay) {
		return nil
	} else {
		reason = fmt.Sprintf("executor wait failed: %v: %s", err, stderr)
	}
	return &executor.FailedEvent{Action: executor.ActionFailed, TaskID: taskID, Reason: reason, AttemptCount: 1}
}
