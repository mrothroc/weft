package adhoclease_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"runtime"
	"testing"
	"time"

	"wefthq.dev/weft/internal/daemon/adhoclease"
)

func holdRenewalWriter(t *testing.T, f *fixture) func() {
	t.Helper()
	conn, err := f.db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = conn.ExecContext(t.Context(), "BEGIN IMMEDIATE"); err != nil {
		_ = conn.Close()
		t.Fatal(err)
	}
	return func() {
		if _, err := conn.ExecContext(context.Background(), "ROLLBACK"); err != nil {
			t.Error(err)
		}
		if err := conn.Close(); err != nil {
			t.Error(err)
		}
	}
}

func TestRenewalAutocommitImmediateBusy(t *testing.T) {
	f := newFixture(t)
	g := f.grant(t)
	release := holdRenewalWriter(t, f)
	defer release()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	start := time.Now()
	_, err := f.store.Renew(ctx, g)
	elapsed := time.Since(start)
	var coded interface{ Code() int }
	if !errors.As(err, &coded) || coded.Code()&255 != 5 || ctx.Err() != nil {
		t.Fatalf("autocommit contention did not return immediate BUSY: elapsed=%s err=%v ctx=%v", elapsed, err, ctx.Err())
	}
	t.Logf("held BEGIN IMMEDIATE; renewal autocommit UPDATE returned primary=%d in %s with live request context", coded.Code()&255, elapsed)
}

// TestRenewalDriverBusyWaitIgnoresCancellation pins why production renewal
// connections carry no busy_timeout: once the SQLite driver is inside its busy
// handler, cancelling the request context does not return the call; only the
// lock holder can end the wait.
//
// The barriers are deterministic, never a wall-clock cutoff:
//   - the busy wait cannot end on its own (busy_timeout far beyond any test run)
//     while this test holds the writer, so it cannot be missed;
//   - the driver is observed inside SQLite's busy callback through a full,
//     untruncated goroutine dump, however long the scheduler takes to get there;
//   - the call must still be pending after cancellation while the writer is
//     held, and returns (succeeding, or reporting the cancellation) only once
//     the writer is released.
//
// The positive waits carry a generous hang bound (busyWaitHangBound) so a real
// hang fails as this test's own error, naming the barrier, instead of a
// binary-wide timeout panic.
//
// Slow scheduling can only delay the driver, never make it return early, so
// load cannot fail the real driver. A driver that honoured cancellation during
// the busy wait returns before the release and fails.
func TestRenewalDriverBusyWaitIgnoresCancellation(t *testing.T) {
	f := newFixture(t)
	g := f.grant(t)
	db, err := sql.Open("sqlite", f.config.Path+"?_pragma=busy_timeout(3600000)")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	}()
	conn, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := conn.Close(); err != nil {
			t.Error(err)
		}
	}()
	restore := adhoclease.SwapRenewalForTest(f.store, conn)
	defer restore()
	release := holdRenewalWriter(t, f)
	released := false
	defer func() {
		if !released {
			release()
		}
	}()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result := make(chan error, 1)
	go func() { _, err := f.store.Renew(ctx, g); result <- err }()

	// Barrier 1: the driver is inside SQLite's busy callback.
	entered := busyWaitHangDeadline(t)
	for !goroutinesContain("_sqliteDefaultBusyCallback") {
		select {
		case err := <-result:
			t.Fatalf("driver returned before entering the busy wait while the writer is held: %v", err)
		default:
		}
		if time.Now().After(entered) {
			t.Fatalf("barrier 1 not reached: the driver did not enter SQLite's busy callback before the hang bound (%s, capped below the test deadline) while the writer was held", busyWaitHangBound)
		}
		runtime.Gosched()
	}
	cancel()

	// Barrier 2: cancellation does not end the wait while the writer is held.
	// Waiting longer can only make a pending call more certain, so this bound
	// cannot flake under load; it gives a cancellation-honouring driver room
	// to return.
	select {
	case err := <-result:
		t.Fatalf("driver busy wait was interrupted by cancellation while the writer was held: %v", err)
	case <-time.After(250 * time.Millisecond):
	}
	// The busy handler loops (callback, sleep, retry the lock), so one dump can
	// land between callbacks while the call is still pending. Still waiting means
	// the driver is seen in the callback again before it returns.
	reentered := busyWaitHangDeadline(t)
	for !goroutinesContain("_sqliteDefaultBusyCallback") {
		select {
		case err := <-result:
			t.Fatalf("driver left the busy wait after cancellation while the writer was held: %v", err)
		default:
		}
		if time.Now().After(reentered) {
			t.Fatalf("barrier 2 not reached: after cancellation the driver was not seen in SQLite's busy callback again before the hang bound (%s, capped below the test deadline)", busyWaitHangBound)
		}
		runtime.Gosched()
	}

	// Only the lock holder ends the wait; the cancelled call then reports it.
	release()
	released = true
	returned := time.NewTimer(time.Until(busyWaitHangDeadline(t)))
	defer returned.Stop()
	select {
	case err := <-result:
		// The lock retry and the driver's cancellation interrupt race once the
		// writer is released: the call either completes (cancellation was never
		// observed) or reports the cancellation. Either way cancellation did
		// not end the busy wait; any other outcome is a failure.
		if err != nil && !errors.Is(err, context.Canceled) {
			t.Fatalf("after the writer was released the cancelled renewal returned %v, want success or context.Canceled", err)
		}
	case <-returned.C:
		t.Fatalf("barrier 3 not reached: the cancelled renewal did not return before the hang bound (%s, capped below the test deadline) after the writer was released", busyWaitHangBound)
	}
}

// busyWaitHangBound reports a genuine hang as this test's own failure. It is
// not a speed assumption: every barrier above holds however slowly the
// scheduler runs, so the bound only fires when a barrier will never be met.
const busyWaitHangBound = 2 * time.Minute

// busyWaitHangMargin leaves the failure and cleanup time before go test's
// binary-wide deadline panics.
const busyWaitHangMargin = 5 * time.Second

// busyWaitHangDeadline is now plus busyWaitHangBound, capped below the test
// binary's deadline.
func busyWaitHangDeadline(t *testing.T) time.Time {
	t.Helper()
	bound := time.Now().Add(busyWaitHangBound)
	if deadline, ok := t.Deadline(); ok {
		if capped := deadline.Add(-busyWaitHangMargin); capped.Before(bound) {
			bound = capped
		}
	}
	return bound
}

// goroutinesContain reports whether any goroutine's stack contains frame,
// growing the buffer until the dump is complete so a long dump cannot hide it.
func goroutinesContain(frame string) bool {
	buf := make([]byte, 1<<20)
	for {
		n := runtime.Stack(buf, true)
		if n < len(buf) {
			return bytes.Contains(buf[:n], []byte(frame))
		}
		buf = make([]byte, 2*len(buf))
	}
}
