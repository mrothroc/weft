package worker

import (
	"testing"
	"time"
)

// hangBound detects a hang; it is not an expectation of speed. Every wait that
// uses it blocks on an event the fixture signals, so a slow or loaded host only
// makes the event arrive later, never fail the test.
const hangBound = 30 * time.Second

// hangMargin keeps a hang reported as the test's own failure, with time left for
// its cleanup, before the test binary's deadline panics.
const hangMargin = 5 * time.Second

// eventWait is hangBound, capped below the test binary's deadline.
func eventWait(t *testing.T) time.Duration {
	t.Helper()
	wait := hangBound
	if deadline, ok := t.Deadline(); ok {
		if remaining := time.Until(deadline) - hangMargin; remaining < wait {
			wait = max(remaining, 0)
		}
	}
	return wait
}

// awaitEvent blocks on ch until it delivers or the hang bound passes.
func awaitEvent[T any](t *testing.T, ch <-chan T) (T, bool) {
	t.Helper()
	timer := time.NewTimer(eventWait(t))
	defer timer.Stop()
	select {
	case v := <-ch:
		return v, true
	case <-timer.C:
		var zero T
		return zero, false
	}
}
