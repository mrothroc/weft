package sqliteguard

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"
)

// initializationRetryBackoff is the Go-side pause between initializing BEGIN
// IMMEDIATE attempts after a SQLITE_BUSY that arrived before the installed
// deadline. SQLite's native busy handler counts the wait it requested, not the
// time it actually slept: modernc's Linux usleep is a raw SYS_nanosleep with no
// EINTR resume, so a Go async-preemption signal can cut the sleep short and the
// handler returns SQLITE_BUSY early. Re-arming the attempt under a Go timer
// keeps the wait honest to the caller's deadline.
const initializationRetryBackoff = 2 * time.Millisecond

// SetInitializationDeadline installs the cutoff used to retry an initializing
// BEGIN IMMEDIATE that reports SQLITE_BUSY before the caller's deadline. The
// store installs it only for a deadline-bounded existing-store open and clears
// it after initialization; an unset deadline (the zero value) disables the
// retry, so unbounded opens and every non-initialization transaction keep the
// driver's single-attempt behavior.
func (b *Boundary) SetInitializationDeadline(deadline time.Time) {
	b.initDeadline.Store(deadline.UnixNano())
}

// ClearInitializationDeadline removes the initializing retry cutoff.
func (b *Boundary) ClearInitializationDeadline() { b.initDeadline.Store(0) }

// initializationRetryDeadline reports the installed cutoff, but only while the
// boundary is initializing. Every other caller gets "no deadline".
func (b *Boundary) initializationRetryDeadline() (time.Time, bool) {
	if !b.initializing.Load() {
		return time.Time{}, false
	}
	nanos := b.initDeadline.Load()
	if nanos == 0 {
		return time.Time{}, false
	}
	return time.Unix(0, nanos), true
}

// beginImmediate acquires the database writer with BEGIN IMMEDIATE. It never
// touches c.inTransaction: callers own that bookkeeping. Outside an initializing
// bounded open it makes exactly one attempt and returns MapError(err), exactly
// as the raw driver call did before. Under an installed deadline it retries a
// typed native SQLITE_BUSY with a Go-timed pause until the deadline, then wraps
// context.DeadlineExceeded so errors.Is still holds.
func (c *connection) beginImmediate(ctx context.Context) error {
	deadline, retry := c.b.initializationRetryDeadline()
	var lastBusy error
	for {
		err := c.attemptBeginImmediate(ctx)
		if err == nil {
			return nil
		}
		if !retry || !IsContention(err) {
			return MapError(err)
		}
		lastBusy = err
		if !time.Now().Before(deadline) {
			return initializationDeadlineError(lastBusy)
		}
		wait := initializationRetryBackoff
		if remaining := time.Until(deadline); remaining < wait {
			wait = remaining
		}
		if wait <= 0 {
			return initializationDeadlineError(lastBusy)
		}
		time.Sleep(wait)
	}
}

func (c *connection) attemptBeginImmediate(ctx context.Context) error {
	// The hook fires for any initializing BEGIN, independent of whether the
	// retry is active, so a test that removes the retry sees the injected
	// error escape instead of having the injection suppressed with it. It is
	// nil in production, so only the real BEGIN IMMEDIATE has any effect there.
	if c.b.initializing.Load() {
		if hook := initializationBeginHook.Load(); hook != nil {
			if err := (*hook)(); err != nil {
				return err
			}
		}
	}
	_, err := c.raw.ExecContext(ctx, "BEGIN IMMEDIATE", nil)
	return err
}

// initializationDeadlineError reports that the initializing BEGIN IMMEDIATE
// exhausted the caller's deadline while SQLite kept reporting contention. It
// carries both the deadline and the last native SQLITE_BUSY: errors.Is still
// reports context.DeadlineExceeded, and IsContention sees the contention that
// was actually observed, so an acquisition caller classifies the refusal as
// busy rather than as a pristine expiry. The retry loop only reaches this point
// after IsContention was true, so no caller may use the joined busy to re-arm
// another wait past the deadline.
func initializationDeadlineError(lastBusy error) error {
	return fmt.Errorf("initializing BEGIN IMMEDIATE: %w", errors.Join(context.DeadlineExceeded, lastBusy))
}

// initializationBeginHook, when installed by a test binary, runs before each
// initializing BEGIN IMMEDIATE attempt and, when it returns a non-nil error,
// that error is treated as the attempt's result. It reproduces the native
// under-sleep without depending on scheduler timing. Production never installs
// it, so a release binary takes exactly one real attempt per loop iteration.
var initializationBeginHook atomic.Pointer[func() error]

// SetInitializationBeginHookForTest installs a test-only hook consulted before
// the real initializing BEGIN IMMEDIATE. It panics outside a test binary; the
// returned restore function must run from t.Cleanup.
func SetInitializationBeginHookForTest(hook func() error) (restore func()) {
	if !testing.Testing() {
		panic("sqliteguard.SetInitializationBeginHookForTest called outside a test binary")
	}
	previous := initializationBeginHook.Swap(&hook)
	return func() { initializationBeginHook.Store(previous) }
}
