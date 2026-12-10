// Package contextio provides context-bounded I/O on pollable, exclusively owned
// writers. It has no knowledge of protocols or process lifecycles.
package contextio

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"
)

// DeadlineWriter supports interrupting a synchronous write through the poller.
type DeadlineWriter interface {
	io.Writer
	SetWriteDeadline(time.Time) error
}

// DeadlineError identifies failure to set, interrupt, or reset a write deadline.
type DeadlineError struct {
	Operation string
	Err       error
}

func (e *DeadlineError) Error() string {
	return fmt.Sprintf("write deadline %s failed: %v", e.Operation, e.Err)
}
func (e *DeadlineError) Unwrap() error { return e.Err }

// Write performs one synchronous write and joins its cancellation callback before
// resetting the deadline and returning. The caller must serialize all writes and
// deadline changes until return. started is true once the writer may be affected,
// including a failed initial deadline operation. No write can outlive this call.
// interruptFailure, when nonnil, must physically interrupt the owned writer if a
// cancellation deadline cannot be set; it must not wait for Write to return.
func Write(ctx context.Context, w DeadlineWriter, data []byte, interruptFailure func()) (n int, started bool, resultErr error) {
	if err := ctx.Err(); err != nil {
		return 0, false, err
	}
	deadline, _ := ctx.Deadline()
	if err := w.SetWriteDeadline(deadline); err != nil {
		return 0, true, &DeadlineError{Operation: "set", Err: err}
	}
	done := make(chan error, 1)
	stop := context.AfterFunc(ctx, func() {
		err := w.SetWriteDeadline(time.Now())
		if err != nil && interruptFailure != nil {
			interruptFailure()
		}
		done <- err
	})
	defer func() {
		var interruptErr error
		if !stop() {
			interruptErr = <-done
			if interruptErr != nil && resultErr == nil {
				resultErr = &DeadlineError{Operation: "cancel", Err: interruptErr}
			}
		}
		resetErr := w.SetWriteDeadline(time.Time{})
		// The poller may beat the context timer goroutine. Keep deadline identity.
		if errors.Is(resultErr, os.ErrDeadlineExceeded) && !deadline.IsZero() && !time.Now().Before(deadline) {
			resultErr = context.DeadlineExceeded
		}
		if resultErr != nil && ctx.Err() != nil && (interruptErr != nil || errors.Is(resultErr, os.ErrDeadlineExceeded)) {
			resultErr = ctx.Err()
		}
		if resetErr != nil {
			resultErr = errors.Join(resultErr, &DeadlineError{Operation: "reset", Err: resetErr})
		}
	}()
	if err := ctx.Err(); err != nil {
		return 0, true, err
	}
	n, resultErr = w.Write(data)
	if resultErr == nil && n != len(data) {
		resultErr = io.ErrShortWrite
	}
	return n, true, resultErr
}
