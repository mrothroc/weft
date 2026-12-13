package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/internal/sqliteguard"
)

// TestExistingStoreOpenNeverReturnsBusyBeforeDeadline proves a deadline-bounded
// existing-store open never surfaces an early SQLITE_BUSY. SQLite's native busy
// handler counts the wait it requested, not the time it actually slept: a Go
// async-preemption signal can cut modernc's raw nanosleep short, so the handler
// returns SQLITE_BUSY while the caller's deadline is still in the future. The
// initializing BEGIN IMMEDIATE must retry that contention under a Go timer
// until the deadline and then report context.DeadlineExceeded.
//
// A foreign writer holds the write lock for the whole open, so the retry cannot
// succeed. The hook injects a genuine SQLITE_BUSY at the first initializing
// BEGIN, reproducing the under-sleep deterministically; without the retry that
// injected error escapes before the deadline.
func TestExistingStoreOpenNeverReturnsBusyBeforeDeadline(t *testing.T) {
	store := newTestStore(t)

	lock, err := sql.Open("sqlite", store.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lock.Exec("BEGIN IMMEDIATE"); err != nil {
		_ = lock.Close()
		t.Fatalf("holding writer lock: %v", err)
	}
	defer func() {
		_, _ = lock.Exec("ROLLBACK")
		_ = lock.Close()
	}()

	injected := captureSQLiteBusy(t, store.dbPath)
	var attempts atomic.Int32
	restore := sqliteguard.SetInitializationBeginHookForTest(func() error {
		if attempts.Add(1) == 1 {
			return injected
		}
		return nil
	})
	t.Cleanup(restore)

	const budget = 200 * time.Millisecond
	ctx, cancel := context.WithTimeout(t.Context(), budget)
	defer cancel()
	deadline, _ := ctx.Deadline()
	start := time.Now()
	opened, err := NewWithContext(ctx, store.dbPath, store.projectRoot, false, WithExistingFile())
	elapsed := time.Since(start)
	if opened != nil {
		t.Cleanup(func() { _ = opened.Close() })
	}
	if opened != nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("open returned opened=%t err=%v after %v, want context.DeadlineExceeded", opened != nil, err, elapsed)
	}
	if IsRetryableBusy(err) {
		t.Fatalf("open surfaced a raw busy error before the deadline: %v", err)
	}
	if time.Now().Before(deadline) {
		t.Fatalf("open returned before its deadline: elapsed=%v", elapsed)
	}
	if attempts.Load() < 2 {
		t.Fatalf("initializing BEGIN was attempted %d time(s), want the retry to re-arm it", attempts.Load())
	}
}

// captureSQLiteBusy returns a genuine SQLITE_BUSY *sqlite.Error from a
// zero-busy-timeout BEGIN IMMEDIATE while another connection holds the writer.
func captureSQLiteBusy(t *testing.T, dbPath string) error {
	t.Helper()
	probe, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer probe.Close()
	conn, err := probe.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(t.Context(), "PRAGMA busy_timeout=0"); err != nil {
		t.Fatal(err)
	}
	_, err = conn.ExecContext(t.Context(), "BEGIN IMMEDIATE")
	if err == nil {
		t.Fatal("expected SQLITE_BUSY from a locked store")
	}
	return err
}
