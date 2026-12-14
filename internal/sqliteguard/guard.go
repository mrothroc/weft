package sqliteguard

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"strings"
	"sync/atomic"
	"time"

	sqlite "modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// LegacyPredicate describes the only ordinary-access state. Missing or
// partially changed ownership evidence never re-enables ordinary traffic.
const LegacyPredicate = `singleton=1 AND phase='legacy' AND permit_active=0 AND epoch=0 AND migration_id='' AND source_fingerprint='' AND mapping_digest='' AND provider_namespace='' AND repo_root='' AND json(plan)='{}'`

type MaintenanceError struct {
	Reason    string
	SessionID string
}

func (e *MaintenanceError) Error() string {
	if e.SessionID != "" {
		return "store maintenance refused for session " + e.SessionID + ": " + e.Reason
	}
	return "store maintenance refused: " + e.Reason
}

// ownerReadContention preserves native lock evidence from a metadata read.
// It is not an ownership refusal; callers may retry only after reacquiring
// their native reservation and reading the owner again.
type ownerReadContention struct{ error }

func (e *ownerReadContention) Unwrap() error { return e.error }

// IsContention reports typed native SQLite BUSY or LOCKED evidence. It does
// not classify an ownership refusal or grant permission to retry an effect.
func IsContention(err error) bool {
	var native *sqlite.Error
	return errors.As(err, &native) && (native.Code()&0xff == sqlite3.SQLITE_BUSY || native.Code()&0xff == sqlite3.SQLITE_LOCKED)
}

// OwnerReadError classifies a failed owner-evidence read without granting any
// effect authority. Cancellation and native contention retain their causes;
// other failures remain a typed unavailable-state refusal.
func OwnerReadError(err error) error { return ownerReadError(err, "state_unavailable") }

func ownerReadError(err error, reason string) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	if IsContention(err) {
		return &ownerReadContention{err}
	}
	return &ownerRefusalError{refusal: &MaintenanceError{Reason: reason}, cause: &ownerReadCause{cause: err}}
}

type ownerReadKey struct{}

// OwnerReadContext is for already-authorized owner metadata/recovery reads.
// It bypasses no write trigger and grants no mutation or activation permission.
func OwnerReadContext(ctx context.Context) context.Context {
	return context.WithValue(ctx, ownerReadKey{}, true)
}

type Boundary struct {
	table        string
	enabled      atomic.Bool
	initializing atomic.Bool
	required     atomic.Bool
	// initDeadline is the unix-nano cutoff for retrying an initializing BEGIN
	// IMMEDIATE that reports SQLITE_BUSY before the caller's deadline. Zero
	// disables the retry. See initialization.go.
	initDeadline atomic.Int64
}

func (b *Boundary) Enable() {
	b.required.Store(true)
	b.initializing.Store(false)
	b.enabled.Store(true)
}
func (b *Boundary) BeginInitialization() { b.initializing.Store(true); b.enabled.Store(true) }

// Open preserves the registered driver's functions and connection hooks.
//
// pragmas runs, in order, on every connection the pool opens, so a connection
// database/sql replaces (for example after the driver reports it bad) carries
// the same per-connection settings as the first. A pragma that fails refuses
// the connection. Connection-local settings such as busy_timeout, foreign_keys
// and query_only belong here, never in a one-shot db.Exec.
func Open(path, table string, pragmas []string) (*sql.DB, *Boundary, error) {
	if !identifier(table) {
		return nil, nil, errors.New("invalid maintenance table")
	}
	base, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, nil, err
	}
	d := base.Driver()
	if err = base.Close(); err != nil {
		return nil, nil, err
	}
	b := &Boundary{table: table}
	return sql.OpenDB(&connector{driver: d, path: path, boundary: b, pragmas: append([]string(nil), pragmas...)}), b, nil
}
func identifier(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c != '_' && (c < 'a' || c > 'z') {
			return false
		}
	}
	return true
}

type connector struct {
	driver   driver.Driver
	path     string
	boundary *Boundary
	pragmas  []string
}

func (c *connector) Driver() driver.Driver { return c.driver }
func (c *connector) Connect(ctx context.Context) (driver.Conn, error) {
	inner, e := c.driver.Open(c.path)
	if e != nil {
		return nil, e
	}
	raw, ok := inner.(driverConnection)
	if !ok {
		_ = inner.Close()
		return nil, errors.New("SQLite driver lacks contextual owner operations")
	}
	for _, pragma := range c.pragmas {
		if _, e = raw.ExecContext(ctx, pragma, nil); e != nil {
			_ = inner.Close()
			return nil, errors.Join(errors.New(`applying connection pragma "`+pragma+`"`), e)
		}
	}
	return &connection{Conn: inner, raw: raw, b: c.boundary}, nil
}

type driverConnection interface {
	driver.Conn
	driver.QueryerContext
	driver.ExecerContext
	driver.ConnBeginTx
}
type connection struct {
	driver.Conn
	raw           driverConnection
	b             *Boundary
	inTransaction bool
}

func (c *connection) check(ctx context.Context, q string) error {
	if !c.b.enabled.Load() || ctx.Value(ownerReadKey{}) == true {
		return nil
	}
	// Write/RETURNING statements are protected by owner triggers. Reading a
	// marker before a writer reservation would pin a premature WAL snapshot.
	if !readStatement(q) {
		return nil
	}
	rows, err := c.raw.QueryContext(ctx, `SELECT CASE WHEN `+LegacyPredicate+` THEN 1 ELSE 0 END FROM `+c.b.table+` WHERE singleton=1`, nil)
	if err != nil {
		if !c.b.required.Load() {
			var missing *sqlite.Error
			if errors.As(err, &missing) && strings.Contains(missing.Error(), "no such table:") {
				return nil
			}
		}
		return ownerReadError(err, "state_unavailable")
	}
	defer func() { _ = rows.Close() }()
	values := make([]driver.Value, 1)
	if err = rows.Next(values); err != nil {
		if !c.b.required.Load() && errors.Is(err, io.EOF) {
			return nil
		}
		return ownerReadError(err, "state_missing")
	}
	c.b.required.Store(true)
	if values[0] != int64(1) {
		return &ownerRefusalError{refusal: &MaintenanceError{Reason: "owner_unavailable"}, cause: &MaintenanceError{Reason: "read_fence_nonlegacy"}}
	}
	return nil
}
func (c *connection) Prepare(q string) (driver.Stmt, error) {
	s, e := c.Conn.Prepare(q)
	if e != nil {
		return nil, e
	}
	return &statement{Stmt: s, c: c, q: q}, nil
}
func (c *connection) PrepareContext(ctx context.Context, q string) (driver.Stmt, error) {
	if p, ok := c.Conn.(driver.ConnPrepareContext); ok {
		s, e := p.PrepareContext(ctx, q)
		if e != nil {
			return nil, e
		}
		return &statement{Stmt: s, c: c, q: q}, nil
	}
	return c.Prepare(q)
}
func readStatement(q string) bool {
	first, _ := sqlKeyword(q)
	switch first {
	case "SELECT", "PRAGMA", "WITH", "EXPLAIN":
		return true
	}
	return false
}
func (c *connection) query(ctx context.Context, q string, execute func() (driver.Rows, error)) (driver.Rows, error) {
	// The guard and data share a snapshot. Closing the cursor releases an
	// autocommit reader's transaction; borrowed transactions keep their owner.
	own := c.b.enabled.Load() && !c.inTransaction && ctx.Value(ownerReadKey{}) != true && readStatement(q)
	finish := func() error { return nil }
	if own {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		// A driver interrupt just before BEGIN steps can report cancellation
		// despite opening a transaction. Keep this deferred BEGIN (no lock
		// acquisition) paired with cleanup. The fence and data reads still
		// use the caller's context and roll back on cancellation.
		if _, err := c.raw.ExecContext(context.WithoutCancel(ctx), "BEGIN", nil); err != nil {
			return nil, err
		}
		c.inTransaction = true
		finish = func() error {
			defer func() { c.inTransaction = false }()
			_, err := c.raw.ExecContext(context.WithoutCancel(ctx), "COMMIT", nil)
			if err != nil {
				_, _ = c.raw.ExecContext(context.WithoutCancel(ctx), "ROLLBACK", nil)
			}
			return err
		}
	}
	fail := func(err error) (driver.Rows, error) {
		if own {
			_, _ = c.raw.ExecContext(context.WithoutCancel(ctx), "ROLLBACK", nil)
			c.inTransaction = false
		}
		return nil, MapError(err)
	}
	if err := c.check(ctx, q); err != nil {
		return fail(err)
	}
	rows, err := execute()
	if err != nil {
		return fail(err)
	}
	return &checkedRows{Rows: rows, finish: finish}, nil
}
func (c *connection) QueryContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	return c.query(ctx, q, func() (driver.Rows, error) { return c.raw.QueryContext(ctx, q, args) })
}
func (c *connection) ExecContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	// Serialize the maintenance recheck with autocommit schema repair. Within
	// an existing transaction the caller already owns its writer reservation.
	if schemaStatement(q) {
		keyword, _ := sqlKeyword(q)
		owned := !c.inTransaction && keyword != "VACUUM"
		committed := false
		if owned {
			if err := c.beginImmediate(ctx); err != nil {
				return nil, err
			}
			defer func() {
				if !committed {
					_, _ = c.raw.ExecContext(context.WithoutCancel(ctx), "ROLLBACK", nil)
				}
			}()
		}
		if err := c.check(ctx, "SELECT"); err != nil {
			return nil, err
		}
		result, err := c.raw.ExecContext(ctx, q, args)
		if err == nil && owned {
			_, err = c.raw.ExecContext(ctx, "COMMIT", nil)
			committed = err == nil
		}
		return result, MapError(err)
	}
	result, err := c.raw.ExecContext(ctx, q, args)
	if err == nil {
		keyword, tail := sqlKeyword(q)
		switch keyword {
		case "BEGIN":
			c.inTransaction = true
		case "COMMIT", "END":
			c.inTransaction = false
		case "ROLLBACK":
			next, rest := sqlKeyword(tail)
			if next == "TRANSACTION" {
				next, _ = sqlKeyword(rest)
			}
			if next != "TO" {
				c.inTransaction = false
			}
		}
	}
	return result, MapError(err)
}
func (c *connection) BeginTx(ctx context.Context, o driver.TxOptions) (driver.Tx, error) {
	if c.b.initializing.Load() {
		if err := c.beginImmediate(ctx); err != nil {
			return nil, err
		}
		c.inTransaction = true
		return &initializationTx{c: c}, nil
	}
	tx, err := c.raw.BeginTx(ctx, o)
	if err != nil {
		return nil, err
	}
	c.inTransaction = true
	return &transaction{Tx: tx, c: c}, nil
}

type transaction struct {
	driver.Tx
	c *connection
}

func (t *transaction) Commit() error {
	defer func() { t.c.inTransaction = false }()
	if err := t.Tx.Commit(); err != nil {
		return finishFailedCommit(t.c.raw, MapError(err))
	}
	return nil
}
func (t *transaction) Rollback() error {
	defer func() { t.c.inTransaction = false }()
	return MapError(t.Tx.Rollback())
}
func (c *connection) CheckNamedValue(v *driver.NamedValue) error {
	if n, ok := c.Conn.(driver.NamedValueChecker); ok {
		return n.CheckNamedValue(v)
	}
	return driver.ErrSkip
}
func (c *connection) ResetSession(ctx context.Context) error {
	c.inTransaction = false
	if r, ok := c.Conn.(driver.SessionResetter); ok {
		return r.ResetSession(ctx)
	}
	return nil
}
func (c *connection) IsValid() bool {
	if v, ok := c.Conn.(driver.Validator); ok {
		return v.IsValid()
	}
	return true
}

type statement struct {
	driver.Stmt
	c *connection
	q string
}

func (s *statement) Query(v []driver.Value) (driver.Rows, error) {
	named := make([]driver.NamedValue, len(v))
	for i, value := range v {
		named[i] = driver.NamedValue{Ordinal: i + 1, Value: value}
	}
	return s.QueryContext(context.Background(), named)
}
func (s *statement) QueryContext(ctx context.Context, v []driver.NamedValue) (driver.Rows, error) {
	return s.c.query(ctx, s.q, func() (driver.Rows, error) {
		if q, ok := s.Stmt.(driver.StmtQueryContext); ok {
			return q.QueryContext(ctx, v)
		}
		return nil, driver.ErrSkip
	})
}
func (s *statement) ExecContext(ctx context.Context, v []driver.NamedValue) (driver.Result, error) {
	if schemaStatement(s.q) {
		return s.c.ExecContext(ctx, s.q, v)
	}
	if e, ok := s.Stmt.(driver.StmtExecContext); ok {
		result, err := e.ExecContext(ctx, v)
		return result, MapError(err)
	}
	return nil, driver.ErrSkip
}

// MapError keeps the driver's unrelated failures intact.
func MapError(err error) error {
	var e *sqlite.Error
	if errors.As(err, &e) && e.Code() == sqlite3.SQLITE_CONSTRAINT_TRIGGER && strings.Contains(e.Error(), "decision_migration_blocked") {
		return &MaintenanceError{Reason: "writer_blocked"}
	}
	return err
}
func schemaStatement(q string) bool {
	first := strings.Fields(sqlBody(q))
	if len(first) == 0 {
		return false
	}
	switch strings.ToUpper(first[0]) {
	case "CREATE", "DROP", "ALTER", "VACUUM", "ATTACH", "DETACH":
		return true
	}
	return false
}

type initializationTx struct{ c *connection }

// failedCommitRollbackBudget bounds the cleanup ROLLBACK after a failed COMMIT.
const failedCommitRollbackBudget = 5 * time.Second

// rollbackAfterFailedCommit ends a transaction that a failed COMMIT left open.
// Tests replace it to prove a connection that cannot be cleaned is discarded.
var rollbackAfterFailedCommit = func(ctx context.Context, raw driverConnection) error {
	_, err := raw.ExecContext(ctx, "ROLLBACK", nil)
	return err
}

// finishFailedCommit keeps a connection with an open transaction out of the
// pool. SQLite can leave the transaction open when COMMIT fails (for example
// SQLITE_BUSY in a rollback-journal database), and database/sql marks the Tx
// done before COMMIT, so its later Rollback never reaches the driver. The
// ROLLBACK here clears it; if that cannot be proven, joining driver.ErrBadConn
// makes database/sql discard the connection instead of reusing it.
func finishFailedCommit(raw driverConnection, commitErr error) error {
	ctx, cancel := context.WithTimeout(context.Background(), failedCommitRollbackBudget)
	defer cancel()
	if err := rollbackAfterFailedCommit(ctx, raw); err != nil && !IsNoActiveTransaction(err) {
		return errors.Join(commitErr, driver.ErrBadConn)
	}
	return commitErr
}

// IsNoActiveTransaction recognises SQLite's refusal to roll back when SQLite
// already ended the transaction, which leaves the connection clean.
func IsNoActiveTransaction(err error) bool {
	var native *sqlite.Error
	return errors.As(err, &native) && native.Code() == sqlite3.SQLITE_ERROR &&
		strings.Contains(native.Error(), "no transaction is active")
}

func (t *initializationTx) Commit() error {
	// The cleanup ROLLBACK runs on the raw connection, so clear the flag here.
	defer func() { t.c.inTransaction = false }()
	if _, err := t.c.ExecContext(context.Background(), "COMMIT", nil); err != nil {
		return finishFailedCommit(t.c.raw, MapError(err))
	}
	return nil
}
func (t *initializationTx) Rollback() error {
	_, err := t.c.ExecContext(context.Background(), "ROLLBACK", nil)
	return MapError(err)
}

// sqlBody skips leading comments before classifying a statement.
func sqlBody(q string) string {
	for {
		q = strings.TrimSpace(q)
		if strings.HasPrefix(q, "--") {
			if end := strings.IndexByte(q, '\n'); end >= 0 {
				q = q[end+1:]
				continue
			}
			return ""
		}
		if strings.HasPrefix(q, "/*") {
			if end := strings.Index(q[2:], "*/"); end >= 0 {
				q = q[end+4:]
				continue
			}
			return ""
		}
		return q
	}
}

// sqlKeyword reads a complete keyword, leaving punctuation and comments out
// of classification while retaining the tail for transaction modifiers.
func sqlKeyword(q string) (string, string) {
	q = sqlBody(q)
	for strings.HasPrefix(q, ";") {
		q = sqlBody(q[1:])
	}
	end := 0
	for end < len(q) {
		c := q[end]
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '_' {
			break
		}
		end++
	}
	return strings.ToUpper(q[:end]), q[end:]
}

// ownerRefusalError preserves the stable refusal while retaining bounded,
// typed evidence. Formatting never exposes the raw query or source path.
type ownerRefusalError struct{ refusal, cause error }

func (e *ownerRefusalError) Error() string   { return e.refusal.Error() }
func (e *ownerRefusalError) Unwrap() []error { return []error{e.refusal, e.cause} }

type ownerReadCause struct{ cause error }

func (e *ownerReadCause) Error() string {
	return "sqliteguard.ownerReadError: owner evidence read failed"
}
func (e *ownerReadCause) Unwrap() error { return e.cause }
