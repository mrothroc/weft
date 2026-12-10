package sqlite

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// RenewalSQLTrace records the real driver's statements and injects test failures.
// It is exported only in the test build for the external bridge consumer test.
type RenewalSQLTrace struct {
	mu         sync.Mutex
	statements []string
	before     func(context.Context, string) error
	afterClose func(context.Context, string)
}

func (t *RenewalSQLTrace) Reset(before func(context.Context, string) error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.statements = nil
	t.before = before
	t.afterClose = nil
}

// AfterRowsClose observes completed real rows, including UPDATE RETURNING.
// The callback runs outside trace.mu and after the delegate released its rows.
func (t *RenewalSQLTrace) AfterRowsClose(fn func(context.Context, string)) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.afterClose = fn
}
func (t *RenewalSQLTrace) Statements() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]string(nil), t.statements...)
}
func (t *RenewalSQLTrace) record(ctx context.Context, query string) error {
	query = strings.ToLower(strings.Join(strings.Fields(query), " "))
	t.mu.Lock()
	t.statements = append(t.statements, query)
	before := t.before
	t.mu.Unlock()
	if before != nil {
		return before(ctx, query)
	}
	return nil
}

// RenewalStatementKind identifies the operations guarded by these tests.
func RenewalStatementKind(query string) string {
	switch {
	case query == "begin" || query == "commit" || query == "rollback":
		return query
	case query == "update task_queue set id=id where 0":
		return "writer_reservation"
	case strings.HasPrefix(query, "select id from task_queue") && strings.Contains(query, "not ("):
		return "legacy_lookup"
	case strings.HasPrefix(query, "select status,") && strings.Contains(query, "from task_queue where id=?"):
		return "authority_read"
	case strings.HasPrefix(query, "update task_queue set lease_expires_at=?") && strings.Contains(query, "returning lease_expires_at"):
		return "renewal_update"
	case strings.HasPrefix(query, "select ") && strings.Contains(query, "from tasks where id = ?"):
		return "task_owner_read"
	default:
		return "other"
	}
}

type renewalTraceConnector struct {
	native driver.Driver
	path   string
	trace  *RenewalSQLTrace
}

func (c renewalTraceConnector) Driver() driver.Driver { return c.native }
func (c renewalTraceConnector) Connect(context.Context) (driver.Conn, error) {
	conn, err := c.Driver().Open(c.path)
	if err != nil {
		return nil, err
	}
	return renewalTraceConn{Conn: conn, trace: c.trace}, nil
}

type renewalTraceConn struct {
	driver.Conn
	trace *RenewalSQLTrace
}

func (c renewalTraceConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	if err := c.trace.record(ctx, "BEGIN"); err != nil {
		return nil, err
	}
	tx, err := c.Conn.(driver.ConnBeginTx).BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	return renewalTraceTx{Tx: tx, trace: c.trace}, nil
}
func (c renewalTraceConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if err := c.trace.record(ctx, query); err != nil {
		return nil, err
	}
	return c.Conn.(driver.ExecerContext).ExecContext(ctx, query, args)
}
func (c renewalTraceConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if err := c.trace.record(ctx, query); err != nil {
		return nil, err
	}
	rows, err := c.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
	if err != nil {
		return nil, err
	}
	return &renewalTraceRows{Rows: rows, ctx: ctx, query: strings.ToLower(strings.Join(strings.Fields(query), " ")), trace: c.trace}, nil
}

type renewalTraceRows struct {
	driver.Rows
	ctx   context.Context
	query string
	trace *RenewalSQLTrace
	once  sync.Once
}

func (r *renewalTraceRows) Close() error {
	err := r.Rows.Close()
	r.once.Do(func() {
		r.trace.mu.Lock()
		fn := r.trace.afterClose
		r.trace.mu.Unlock()
		if fn != nil {
			fn(r.ctx, r.query)
		}
	})
	return err
}

// leaveTransactionOpenError models a driver COMMIT failure that leaves SQLite's
// transaction active. Other trace failures retain their rollback behavior.
type leaveTransactionOpenError struct{ error }

type renewalTraceTx struct {
	driver.Tx
	trace *RenewalSQLTrace
}

func (t renewalTraceTx) Commit() error {
	if err := t.trace.record(context.Background(), "COMMIT"); err != nil {
		if failure, ok := err.(leaveTransactionOpenError); ok {
			return failure.error
		}
		// The other trace tests model a rolled-back commit failure.
		return errors.Join(err, t.Tx.Rollback())
	}
	return t.Tx.Commit()
}
func (t renewalTraceTx) Rollback() error {
	if err := t.trace.record(context.Background(), "ROLLBACK"); err != nil {
		return err
	}
	return t.Tx.Rollback()
}

// NewRenewalTraceStoreForTest migrates a real temp database through New, then
// observes it through a context-preserving delegating SQLite driver.
func NewRenewalTraceStoreForTest(t *testing.T, root string, export ...bool) (*SQLiteStore, *RenewalSQLTrace) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "renewal.db")
	store, err := New(path, root, len(export) != 0 && export[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	trace := &RenewalSQLTrace{}
	// Keep the function registrations from the store's actual SQLite driver.
	db := sql.OpenDB(renewalTraceConnector{native: store.db.Driver(), path: path, trace: trace})
	db.SetMaxOpenConns(1)
	store.db = db
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	for _, statement := range []string{"PRAGMA busy_timeout=5000", "PRAGMA foreign_keys=ON"} {
		if _, err := db.ExecContext(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	trace.Reset(nil)
	return store, trace
}
