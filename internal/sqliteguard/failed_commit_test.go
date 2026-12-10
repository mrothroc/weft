package sqliteguard

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
)

// failedCommitStore opens a guard-wrapped rollback-journal store on one pooled
// connection, plus a foreign reader whose open read transaction holds SHARED,
// so the guard's COMMIT cannot take EXCLUSIVE and returns SQLITE_BUSY.
func failedCommitStore(t *testing.T) (db *sql.DB, boundary *Boundary, reader *sql.Conn) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "owner.db")
	db, boundary, err := Open(path, "owner_control", nil)
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	var mode string
	if err = db.QueryRowContext(t.Context(), "PRAGMA journal_mode").Scan(&mode); err != nil || mode != "delete" {
		t.Fatalf("journal_mode = %q, %v; the fixture needs a rollback journal", mode, err)
	}
	if _, err = db.ExecContext(t.Context(), "CREATE TABLE t(x INTEGER)"); err != nil {
		t.Fatal(err)
	}
	foreign, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = foreign.Close() })
	reader, err = foreign.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reader.Close() })
	return db, boundary, reader
}

func holdShared(t *testing.T, reader *sql.Conn) {
	t.Helper()
	if _, err := reader.ExecContext(t.Context(), "BEGIN"); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := reader.QueryRowContext(t.Context(), "SELECT count(*) FROM t").Scan(&n); err != nil {
		t.Fatal(err)
	}
}

func releaseShared(t *testing.T, reader *sql.Conn) {
	t.Helper()
	if _, err := reader.ExecContext(t.Context(), "ROLLBACK"); err != nil {
		t.Fatal(err)
	}
}

// commitBusy runs one write transaction whose COMMIT must fail with BUSY.
func commitBusy(t *testing.T, db *sql.DB, value int) {
	t.Helper()
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = tx.ExecContext(t.Context(), "INSERT INTO t VALUES (?)", value); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(); err == nil || !IsContention(err) {
		t.Fatalf("COMMIT under a foreign SHARED lock = %v, want SQLITE_BUSY", err)
	}
}

// committedValues reads the durable rows from a connection outside the pool.
func committedValues(t *testing.T, reader *sql.Conn) []int {
	t.Helper()
	rows, err := reader.QueryContext(t.Context(), "SELECT x FROM t ORDER BY x")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var values []int
	for rows.Next() {
		var v int
		if err := rows.Scan(&v); err != nil {
			t.Fatal(err)
		}
		values = append(values, v)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return values
}

// A failed COMMIT must never return a connection to the pool with its
// transaction still open: database/sql marks the Tx done before COMMIT, so it
// never rolls back on its own, and every later BEGIN on that connection fails.
func TestFailedCommitDoesNotLeaveOpenTransaction(t *testing.T) {
	for _, tc := range []struct {
		name           string
		initialization bool
	}{{"ordinary", false}, {"initialization", true}} {
		t.Run(tc.name, func(t *testing.T) {
			db, boundary, reader := failedCommitStore(t)
			if tc.initialization {
				boundary.BeginInitialization()
			}
			holdShared(t, reader)
			commitBusy(t, db, 1)

			next, err := db.BeginTx(t.Context(), nil)
			if err != nil {
				t.Fatalf("BEGIN after a failed COMMIT = %v; the pooled connection kept its open transaction", err)
			}
			if err = next.Rollback(); err != nil {
				t.Fatal(err)
			}
			releaseShared(t, reader)
			if _, err = db.ExecContext(t.Context(), "INSERT INTO t VALUES (2)"); err != nil {
				t.Fatal(err)
			}
			if got := committedValues(t, reader); len(got) != 1 || got[0] != 2 {
				t.Fatalf("durable rows = %v, want [2]: the failed transaction must roll back and the later write must persist", got)
			}
		})
	}
}

// When the ROLLBACK after a failed COMMIT also fails, the connection cannot be
// proven clean, so database/sql must discard it rather than reuse it.
func TestFailedCommitDiscardsConnectionWhenRollbackFails(t *testing.T) {
	for _, tc := range []struct {
		name           string
		initialization bool
	}{{"ordinary", false}, {"initialization", true}} {
		t.Run(tc.name, func(t *testing.T) {
			db, boundary, reader := failedCommitStore(t)
			if tc.initialization {
				boundary.BeginInitialization()
			}
			original := rollbackAfterFailedCommit
			rollbackAfterFailedCommit = func(context.Context, driverConnection) error {
				return errors.New("injected rollback failure")
			}
			t.Cleanup(func() { rollbackAfterFailedCommit = original })

			before := pooledConnection(t, db)
			holdShared(t, reader)
			commitBusy(t, db, 1)
			releaseShared(t, reader)
			rollbackAfterFailedCommit = original

			if after := pooledConnection(t, db); after == before {
				t.Fatal("the connection whose ROLLBACK failed was returned to the pool and reused")
			}
			if _, err := db.ExecContext(t.Context(), "INSERT INTO t VALUES (2)"); err != nil {
				t.Fatal(err)
			}
			if got := committedValues(t, reader); len(got) != 1 || got[0] != 2 {
				t.Fatalf("durable rows = %v, want [2]", got)
			}
		})
	}
}

// pooledConnection returns the guard connection the single-connection pool
// hands out next, releasing it again before returning.
func pooledConnection(t *testing.T, db *sql.DB) *connection {
	t.Helper()
	conn, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	var wrapped *connection
	if err = conn.Raw(func(raw any) error {
		var ok bool
		if wrapped, ok = raw.(*connection); !ok {
			return errors.New("unexpected connection")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return wrapped
}

// A held connection whose initialization COMMIT failed has been rolled back,
// so it must not keep reporting an open transaction: the read fence skips
// connections it believes are already inside a transaction.
func TestFailedInitializationCommitClearsTransactionState(t *testing.T) {
	db, boundary, reader := failedCommitStore(t)
	boundary.BeginInitialization()
	conn, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	holdShared(t, reader)
	tx, err := conn.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = tx.ExecContext(t.Context(), "INSERT INTO t VALUES (1)"); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(); err == nil || !IsContention(err) {
		t.Fatalf("COMMIT under a foreign SHARED lock = %v, want SQLITE_BUSY", err)
	}
	if err = conn.Raw(func(raw any) error {
		if raw.(*connection).inTransaction {
			return errors.New("connection still reports an open transaction after its failed COMMIT was rolled back")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
