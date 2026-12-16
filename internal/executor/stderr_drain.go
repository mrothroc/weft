package executor

import (
	"context"
	"io"
	"time"
)

// AwaitStderrDrain waits for a stderr drain to finish, bounded by ctx and by
// bound (the stdio wait delay). On cancellation or expiry it closes the read
// end so the drain's Read returns, waits for the drain, and reports true. It
// proves nothing about processes: a process census does that.
func AwaitStderrDrain(ctx context.Context, done <-chan struct{}, stderr io.Closer, bound time.Duration) (closedEarly bool) {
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
