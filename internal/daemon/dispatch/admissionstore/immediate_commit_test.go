package admissionstore

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/internal/sqliteguard"
)

func commitPointStore(t *testing.T) *Store {
	t.Helper()
	s := New(filepath.Join(t.TempDir(), "daemon.db"))
	if err := s.immediate(t.Context(), func(c *sql.Conn) error {
		_, err := c.ExecContext(t.Context(), "CREATE TABLE commit_point_probe(x INTEGER)")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return s
}

func commitPointRows(t *testing.T, s *Store) int {
	t.Helper()
	db, err := s.open(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	}()
	var n int
	if err := db.QueryRowContext(t.Context(), "SELECT count(*) FROM commit_point_probe").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func replaceImmediateCommit(t *testing.T, replacement func(context.Context, *sql.Conn, func(context.Context, *sql.Conn) error) error) {
	t.Helper()
	original := immediateCommit
	immediateCommit = func(ctx context.Context, conn *sql.Conn) error { return replacement(ctx, conn, original) }
	t.Cleanup(func() { immediateCommit = original })
}

func insertCommitPointRow(c *sql.Conn) error {
	_, err := c.ExecContext(context.Background(), "INSERT INTO commit_point_probe VALUES (1)")
	return err
}

// The caller's deadline decides whether a transaction may commit only up to
// the commit point. Once COMMIT is issued, the reported outcome must be the
// outcome SQLite reached: a caller cancelled while COMMIT runs gets success
// for a committed write, never "context canceled" for a row that is there.
func TestImmediateCommitOutcomeSurvivesCancellationAfterCommitPoint(t *testing.T) {
	s := commitPointStore(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	replaceImmediateCommit(t, func(commitCtx context.Context, conn *sql.Conn, commit func(context.Context, *sql.Conn) error) error {
		cancel()
		return commit(commitCtx, conn)
	})
	err := s.immediate(ctx, insertCommitPointRow)
	if rows := commitPointRows(t, s); err != nil || rows != 1 {
		t.Fatalf("cancellation during COMMIT: err=%v persisted rows=%d; want success and 1 row", err, rows)
	}
}

func TestImmediateCancelledBeforeCommitPointRollsBack(t *testing.T) {
	s := commitPointStore(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	err := s.immediate(ctx, func(c *sql.Conn) error {
		if err := insertCommitPointRow(c); err != nil {
			return err
		}
		cancel()
		return nil
	})
	if rows := commitPointRows(t, s); !errors.Is(err, context.Canceled) || rows != 0 || errors.Is(err, ErrCommitOutcomeUnknown) {
		t.Fatalf("cancelled before the commit point: err=%v persisted rows=%d; want a clean cancellation and 0 rows", err, rows)
	}
}

// A COMMIT that fails after SQLite ended the transaction cannot say whether
// the write landed, so it is reported as outcome-unknown, never as a clean
// failure the caller may simply retry.
func TestImmediateUnprovenCommitFailureIsOutcomeUnknown(t *testing.T) {
	s := commitPointStore(t)
	failure := errors.New("commit reply lost")
	replaceImmediateCommit(t, func(ctx context.Context, conn *sql.Conn, commit func(context.Context, *sql.Conn) error) error {
		if err := commit(ctx, conn); err != nil {
			return err
		}
		return failure
	})
	err := s.immediate(t.Context(), insertCommitPointRow)
	if !errors.Is(err, ErrCommitOutcomeUnknown) || !errors.Is(err, failure) {
		t.Fatalf("COMMIT failure after the transaction ended = %v; want outcome unknown", err)
	}
	if rows := commitPointRows(t, s); rows != 1 {
		t.Fatalf("persisted rows=%d", rows)
	}
}

// A COMMIT that fails while the transaction is still open did not commit: the
// cleanup ROLLBACK proves it, so the failure stays a clean one.
func TestImmediateCommitFailureWithOpenTransactionIsClean(t *testing.T) {
	s := commitPointStore(t)
	failure := errors.New("commit refused")
	replaceImmediateCommit(t, func(context.Context, *sql.Conn, func(context.Context, *sql.Conn) error) error {
		return failure
	})
	err := s.immediate(t.Context(), insertCommitPointRow)
	if !errors.Is(err, failure) || errors.Is(err, ErrCommitOutcomeUnknown) {
		t.Fatalf("COMMIT failure with the transaction open = %v; want a clean failure", err)
	}
	if rows := commitPointRows(t, s); rows != 0 {
		t.Fatalf("persisted rows=%d", rows)
	}
}

// A write interrupted inside fn makes SQLite roll the whole transaction back
// itself (sqlite3_interrupt semantics). Nothing committed, so the failure is
// fn's own, with no "cannot rollback" error from the cleanup appended to it.
func TestImmediateTransactionEndedBeforeCommitPointIsCleanFailure(t *testing.T) {
	s := commitPointStore(t)
	err := s.immediate(t.Context(), func(c *sql.Conn) error {
		if err := insertCommitPointRow(c); err != nil {
			return err
		}
		if _, err := c.ExecContext(context.Background(), "ROLLBACK"); err != nil {
			return err
		}
		return context.DeadlineExceeded
	})
	if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrCommitOutcomeUnknown) || sqliteguard.IsNoActiveTransaction(err) {
		t.Fatalf("transaction ended inside fn = %v; want only fn's error", err)
	}
	if rows := commitPointRows(t, s); rows != 0 {
		t.Fatalf("persisted rows=%d", rows)
	}
}
