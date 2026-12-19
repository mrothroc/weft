package plugin

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"wefthq.dev/weft/internal/contextio"
)

// StdinDeadlineError reports a pipe that cannot provide bounded writes. It is a
// startup refusal on platforms without pollable stdin pipes, never a fallback
// to an unbounded write. Operation identifies the failed deadline operation.
type StdinDeadlineError struct {
	Operation string
	Err       error
}

func (e *StdinDeadlineError) Error() string {
	return fmt.Sprintf("plugin stdin deadline %s failed: %v", e.Operation, e.Err)
}

func (e *StdinDeadlineError) Unwrap() error { return e.Err }

type deadlineStdin interface {
	contextio.DeadlineWriter
	io.Closer
}

func probeStdinDeadline(stdin io.WriteCloser) (deadlineStdin, error) {
	w, ok := stdin.(deadlineStdin)
	if !ok {
		return nil, &StdinDeadlineError{Operation: "probe", Err: os.ErrNoDeadline}
	}
	if err := w.SetWriteDeadline(time.Time{}); err != nil {
		return nil, &StdinDeadlineError{Operation: "probe", Err: err}
	}
	return w, nil
}

// writeStdinLocked owns the write gate through callback join and deadline reset.
// torn reports that the stdin stream may be damaged: a partial frame reached the
// pipe, or the write failed for a reason other than the request's own
// cancellation or deadline. A false torn with a cancellation error means the
// stream is intact and reusable for later requests.
func (t *StdioTransport) writeStdinLocked(ctx context.Context, data []byte) (torn bool, err error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	w, ok := t.stdin.(deadlineStdin)
	if !ok {
		return false, &StdinDeadlineError{Operation: "set", Err: os.ErrNoDeadline}
	}
	n, _, err := contextio.Write(ctx, w, data, func() { _ = w.Close() })
	// Classify the stream before any error rewriting below discards its cause.
	torn = stdinFrameMayBeTorn(n, data, err)
	// A real broken pipe independently proves failure, even if cancellation
	// coincides. Other errors retain the request's cancellation identity.
	if err != nil && ctx.Err() != nil && !isPluginCrash(err) {
		return torn, ctx.Err()
	}
	var deadline *contextio.DeadlineError
	if errors.As(err, &deadline) {
		typed := &StdinDeadlineError{Operation: deadline.Operation, Err: deadline.Err}
		if err == deadline {
			err = typed
		} else {
			err = errors.Join(err, typed)
		}
	}
	return torn, err
}

// stdinFrameMayBeTorn reports whether the stdin stream can no longer be trusted.
// A partial frame reached the pipe, a deadline operation failed, or the write
// failed for any reason other than the request's own cancellation or deadline.
// Zero bytes written with only that cancellation or deadline leaves the stream
// intact: no frame was torn and the next request may reuse it.
func stdinFrameMayBeTorn(n int, data []byte, err error) bool {
	if n > 0 && n < len(data) {
		return true
	}
	if err == nil {
		return false
	}
	var deadline *contextio.DeadlineError
	if errors.As(err, &deadline) {
		return true
	}
	return !errors.Is(err, context.Canceled) &&
		!errors.Is(err, context.DeadlineExceeded) &&
		!errors.Is(err, os.ErrDeadlineExceeded)
}

// writeControlFrame serializes init/shutdown with request frames. Closing may
// send its one shutdown frame; a retired stream permits no further frame.
func (t *StdioTransport) writeControlFrame(ctx context.Context, data []byte) error {
	if err := t.writeMu.LockContext(ctx); err != nil {
		return err
	}
	defer t.writeMu.Unlock()
	if err := t.mu.LockContext(ctx); err != nil {
		return err
	}
	terminal := t.terminalErr
	t.mu.Unlock()
	if terminal != nil {
		return terminal
	}
	torn, err := t.writeStdinLocked(ctx, data)
	if err != nil && torn {
		t.abortStdio("plugin stdin frame could not be completed")
	}
	return err
}

// abortStdio retires the stream without appending a shutdown frame. The existing
// reaper remains the only Wait owner; closing host readers releases its drains.
func (t *StdioTransport) abortStdio(message string) {
	t.mu.Lock()
	if t.terminalErr != nil {
		t.mu.Unlock()
		return
	}
	defer t.finishDiagnostics(true, true)
	t.terminalErr = &ProtocolError{Code: ProtocolCodePluginCrashed, Message: message}
	t.closed = true
	for id, ch := range t.pending {
		ch <- &Response{RequestID: id, Error: t.terminalErr}
		t.finishProgressLocked(id)
		delete(t.pending, id)
		delete(t.progressCallbacks, id)
	}
	stdin, stdout, stderr := t.stdin, t.stdout, t.stderr
	cmd := t.cmd
	t.mu.Unlock()
	t.closeLifetime()
	if stdin != nil {
		_ = stdin.Close()
	}
	if stdout != nil {
		_ = stdout.Close()
	}
	if stderr != nil {
		_ = stderr.Close()
	}
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}
