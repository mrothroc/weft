package sqlite

// DIAGNOSTIC: do not merge.
//
// This file instruments the existing-store open path: on GitHub Linux CI
// runners, a second opener with a 50 ms
// deadline intermittently returns raw "database is locked (5) (SQLITE_BUSY)"
// before the deadline instead of context.DeadlineExceeded. The hypothesis is a
// deferred read->write upgrade on the single pooled connection (SQLite returns
// SQLITE_BUSY immediately, without invoking the busy handler, when a
// transaction that has already read tries to upgrade to a write lock). This
// helper names the exact failing step and reads the connection's transaction
// state (sqlite3_txn_state / sqlite3_get_autocommit) through the modernc
// driver's connection so CI logs prove or refute that. It changes no behavior
// beyond the error text. This branch is diagnostic-only and is never merged.
//
// The transaction state is obtained by reaching the modernc.org/sqlite driver
// connection from (*sql.Conn).Raw and reading its unexported db (uintptr) and
// tls (*libc.TLS) fields with reflect+unsafe, then calling the exported
// modernc.org/sqlite/lib wrappers Xsqlite3_txn_state / Xsqlite3_get_autocommit.
// The probe is fully guarded: any panic or missing field degrades to an
// "unavailable" label instead of affecting the opener.

import (
	"context"
	"database/sql"
	"fmt"
	"reflect"
	"time"
	"unsafe"

	"modernc.org/libc"
	sqlite3 "modernc.org/sqlite/lib"
)

// diagTxnStateName maps a sqlite3_txn_state() value to a short label.
func diagTxnStateName(txn int32) string {
	switch txn {
	case sqlite3.SQLITE_TXN_NONE:
		return "none"
	case sqlite3.SQLITE_TXN_READ:
		return "read"
	case sqlite3.SQLITE_TXN_WRITE:
		return "write"
	default:
		return fmt.Sprintf("%d", txn)
	}
}

// diagTxnState reports the SQLite transaction state of conn's driver
// connection. It never panics: any failure degrades to an "unavailable" string.
func diagTxnState(conn *sql.Conn) (state string) {
	if conn == nil {
		return "unknown"
	}
	state = "unknown"
	func() {
		defer func() {
			if r := recover(); r != nil {
				state = fmt.Sprintf("unavailable(panic:%v)", r)
			}
		}()
		rawErr := conn.Raw(func(driverConn any) error {
			if driverConn == nil {
				return fmt.Errorf("nil driver conn")
			}
			v := reflect.ValueOf(driverConn)
			if v.Kind() != reflect.Pointer || v.IsNil() || v.Elem().Kind() != reflect.Struct {
				return fmt.Errorf("unexpected driver conn type %T", driverConn)
			}
			elem := v.Elem()
			dbField := elem.FieldByName("db")
			tlsField := elem.FieldByName("tls")
			if !dbField.IsValid() || !tlsField.IsValid() {
				return fmt.Errorf("modernc conn fields absent")
			}
			db := uintptr(reflect.NewAt(dbField.Type(), unsafe.Pointer(dbField.UnsafeAddr())).Elem().Uint())
			tls, ok := reflect.NewAt(tlsField.Type(), unsafe.Pointer(tlsField.UnsafeAddr())).Elem().Interface().(*libc.TLS)
			if !ok || tls == nil {
				return fmt.Errorf("nil libc TLS")
			}
			txn := sqlite3.Xsqlite3_txn_state(tls, db, 0)
			auto := sqlite3.Xsqlite3_get_autocommit(tls, db)
			state = fmt.Sprintf("txn_state=%s autocommit=%d", diagTxnStateName(txn), auto)
			return nil
		})
		if rawErr != nil {
			state = "unavailable(" + rawErr.Error() + ")"
		}
	}()
	return state
}

// diagTxnStateFromDB probes the transaction state of a pooled connection
// without ever blocking: when the only connection is checked out it reports
// that instead of waiting for it (which would deadlock a 1-connection pool).
func diagTxnStateFromDB(db *sql.DB) string {
	if db == nil {
		return "unknown"
	}
	stats := db.Stats()
	if stats.MaxOpenConnections > 0 && stats.InUse >= stats.MaxOpenConnections {
		return "conn-in-use"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()
	conn, err := db.Conn(ctx)
	if err != nil {
		return "conn-error(" + err.Error() + ")"
	}
	defer func() { _ = conn.Close() }()
	return diagTxnState(conn)
}

// DIAGNOSTIC: do not merge. Label an error returned by a statement issued
// directly on the pool, recording the pooled connection's transaction state.
func diagStepDB(name string, db *sql.DB, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("diag-step=%s txn=%s: %w", name, diagTxnStateFromDB(db), err)
}

// DIAGNOSTIC: do not merge. Label an error returned by a statement issued on a
// connection the caller already holds (e.g. inside a storeTx).
func diagStepConn(name string, conn *sql.Conn, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("diag-step=%s txn=%s: %w", name, diagTxnState(conn), err)
}

// DIAGNOSTIC: do not merge. Label an error returned from inside a known open
// transaction; the connection is necessarily in a transaction, so no state is
// probed (the *sql.Tx does not expose its connection).
func diagStepTx(name string, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("diag-step=%s txn=in-tx: %w", name, err)
}

// DIAGNOSTIC: do not merge. Label an error from a helper that only sees a
// querier (so no connection is available to probe); the label alone names the
// statement/step.
func diagStep(name string, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("diag-step=%s txn=unprobed: %w", name, err)
}
