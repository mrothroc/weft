package admissionstore

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/internal/sqliteguard/sqliteguardtest"
)

// holdExclusive takes SQLite's exclusive write lock on a fresh (zero-length)
// database file and returns an idempotent release. An opener still treats the
// file as fresh and runs its WAL switch against the held lock.
func holdExclusive(t *testing.T, path string) func() {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	conn, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = conn.ExecContext(t.Context(), "BEGIN EXCLUSIVE"); err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			_, _ = conn.ExecContext(context.WithoutCancel(t.Context()), "ROLLBACK")
			_ = conn.Close()
			_ = db.Close()
		})
	}
}

// The fixture override lets a held WAL lock outlast the 5s production bound.
// Without it the same fixture fails at 5s; this is the red-first proof that the
// fixture fails only on the budget.
func TestStoreOpenBudgetOverrideAllowsHeldLockPastProductionBound(t *testing.T) {
	path := filepath.Join(t.TempDir(), "daemon.db")
	release := holdExclusive(t, path)
	released := make(chan struct{})
	go func() {
		defer close(released)
		time.Sleep(5200 * time.Millisecond)
		release()
	}()
	sqliteguardtest.SetStoreBudgetFromDeadline(t)
	if err := New(path).Initialize(t.Context()); err != nil {
		t.Fatalf("open with override: %v", err)
	}
	<-released
}

// With no override the unchanged 5s production bound still applies: a held WAL
// lock past it fails with the deadline. Removing the bound would let the
// caller's longer deadline decide and turn this test red.
func TestStoreOpenBudgetWithoutOverrideFailsAtProductionBound(t *testing.T) {
	path := filepath.Join(t.TempDir(), "daemon.db")
	release := holdExclusive(t, path)
	defer release()
	ctx, cancel := context.WithTimeout(t.Context(), 7*time.Second)
	defer cancel()
	start := time.Now()
	err := New(path).Initialize(ctx)
	elapsed := time.Since(start)
	if err == nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("open without override = %v, want deadline exceeded", err)
	}
	if elapsed > 6*time.Second {
		t.Fatalf("open without override returned after %v; want the 5s production bound", elapsed)
	}
}
