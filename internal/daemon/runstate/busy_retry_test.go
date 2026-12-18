package runstate

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
)

// holdRunStateExclusiveLock opens a second connection to daemon.db in WAL
// exclusive locking mode and takes a write, so that connection holds the
// exclusive WAL lock. While it is held, the store's zero-wait connection gets
// an immediate SQLITE_BUSY on any statement; the returned stop closes the
// holder after a known hold and waits for the lock to be released.
func holdRunStateExclusiveLock(t *testing.T, s *Store, hold time.Duration) (stop func()) {
	t.Helper()
	db, err := sql.Open("sqlite", s.connectionURI("rw"))
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(t.Context(), "PRAGMA locking_mode=EXCLUSIVE"); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), "CREATE TABLE IF NOT EXISTS run_state_busy_probe(x)"); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		time.Sleep(hold)
		_ = db.Close()
		close(done)
	}()
	return func() { <-done }
}

func initializedRunState(t *testing.T) (*Store, *Writer) {
	t.Helper()
	s := New(filepath.Join(t.TempDir(), "daemon.db"))
	if err := s.Initialize(t.Context()); err != nil {
		t.Fatal(err)
	}
	w := testWriter(t, s, testContext())
	apply(t, w, 0, executor.RunStateMutation{Kind: "init"})
	return s, w
}

// A read that meets a transient lock on daemon.db must retry on Go's clock
// instead of failing the run with the bare SQLITE_BUSY.
func TestRunStateLoadRetriesTransientBusy(t *testing.T) {
	s, w := initializedRunState(t)
	defer holdRunStateExclusiveLock(t, s, 200*time.Millisecond)()
	state, err := w.Load(t.Context(), "run-a")
	if err != nil || state.Revision != 1 {
		t.Fatalf("Load under a transient lock: state=%+v err=%v", state, err)
	}
}

func TestRunStateLookupRetriesTransientBusy(t *testing.T) {
	s, w := initializedRunState(t)
	c, _ := w.ExecutionContext(t.Context())
	defer holdRunStateExclusiveLock(t, s, 200*time.Millisecond)()
	states, err := w.Lookup(t.Context(), executor.ScopeTask{ScopeID: c.ScopeID, Subject: c.Subject})
	if err != nil || len(states) != 1 {
		t.Fatalf("Lookup under a transient lock: states=%d err=%v", len(states), err)
	}
}

// The schema setup that precedes a read runs on the same zero-wait connection
// and must retry too.
func TestRunStateSchemaSetupRetriesTransientBusy(t *testing.T) {
	s, _ := initializedRunState(t)
	defer holdRunStateExclusiveLock(t, s, 200*time.Millisecond)()
	db, err := s.open(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if err := checkReadSchema(t.Context(), db); err != nil {
		t.Fatalf("schema setup under a transient lock: %v", err)
	}
}

// A lock held past the operation's bound still fails, within the bound, and the
// SQLITE_BUSY that caused the exhaustion stays visible.
func TestRunStateBusyBoundPreservesCause(t *testing.T) {
	s, w := initializedRunState(t)
	defer holdRunStateExclusiveLock(t, s, 2*time.Second)()
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := w.Load(ctx, "run-a")
	elapsed := time.Since(start)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("bound not reported: %v", err)
	}
	var coded interface{ Code() int }
	if !errors.As(err, &coded) || coded.Code()&255 != 5 {
		t.Fatalf("busy cause not preserved: %v", err)
	}
	if elapsed > 1500*time.Millisecond {
		t.Fatalf("retry outlived its bound: %s", elapsed)
	}
}
