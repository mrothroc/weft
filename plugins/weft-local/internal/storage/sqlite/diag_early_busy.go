package sqlite

// DIAGNOSTIC: do not merge.
//
// This file instruments the existing-store open path: on GitHub Linux CI
// runners, a second opener with a short deadline returns raw "database is
// locked (5) (SQLITE_BUSY)" before the deadline instead of
// context.DeadlineExceeded. The helpers here name the exact failing step and
// report the connection's SQLite transaction state (sqlite3_txn_state /
// sqlite3_get_autocommit) so CI logs identify the statement. It changes no
// behavior beyond the error text. This branch is diagnostic-only and is never
// merged.
//
// Transaction state: (*sql.Conn).Raw yields the outermost driver connection.
// For this store that is not the modernc.org/sqlite conn directly: sqliteguard
// wraps it in an unexported *sqliteguard.connection that embeds driver.Conn.
// diagDriverDBHandle therefore walks the wrapper chain, unwrapping embedded
// driver-connection fields, until it reaches the modernc conn whose unexported
// fields are db (uintptr) and tls (*libc.TLS). Those two field names are
// defined in a GOOS-independent file in modernc.org/sqlite v1.45.0, so the same
// lookup works on darwin, linux/amd64 and linux/arm64. The module cache could
// not be opened for inspection in this environment, but the field names were
// confirmed by reflection on darwin and the wrapper is GOOS-independent, which
// was the real reason the first probe reported "fields absent" everywhere.
// The probe is fully guarded: any panic or missing field degrades to an
// "unavailable" label instead of affecting the opener.

import (
	"context"
	"database/sql"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"
	"unsafe"

	"modernc.org/libc"
	sqlite3 "modernc.org/sqlite/lib"
)

// diagSanitize keeps a label free of the ': ' that separates diag-step segments
// from their wrapped error, so the histogram can capture the full label.
func diagSanitize(s string) string {
	s = strings.ReplaceAll(s, ":", ";")
	s = strings.ReplaceAll(s, "\n", " ")
	return s
}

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

// diagDriverDBHandle walks a driver connection (and any embedded driver-conn
// wrapper, such as sqliteguard's *connection) until it reaches the modernc conn
// and returns its db handle and TLS pointer.
func diagDriverDBHandle(driverConn any) (uintptr, *libc.TLS, bool) {
	return diagDriverDBHandleDepth(driverConn, 0)
}

func diagDriverDBHandleDepth(driverConn any, depth int) (db uintptr, tls *libc.TLS, ok bool) {
	if driverConn == nil || depth > 8 {
		return 0, nil, false
	}
	v := reflect.ValueOf(driverConn)
	if v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return 0, nil, false
		}
		v = v.Elem()
	}
	if v.Kind() != reflect.Struct {
		return 0, nil, false
	}
	dbField := v.FieldByName("db")
	tlsField := v.FieldByName("tls")
	if dbField.IsValid() && tlsField.IsValid() {
		db = uintptr(reflect.NewAt(dbField.Type(), unsafe.Pointer(dbField.UnsafeAddr())).Elem().Uint())
		tls, _ = reflect.NewAt(tlsField.Type(), unsafe.Pointer(tlsField.UnsafeAddr())).Elem().Interface().(*libc.TLS)
		if db != 0 && tls != nil {
			return db, tls, true
		}
	}
	// sqliteguard.connection embeds the modernc driver connection as "Conn".
	if f := v.FieldByName("Conn"); f.IsValid() && (f.Kind() == reflect.Interface || f.Kind() == reflect.Pointer) && !f.IsNil() {
		if db, tls, ok := diagDriverDBHandleDepth(f.Interface(), depth+1); ok {
			return db, tls, true
		}
	}
	// Generic fallback: any exported embedded driver-connection field.
	for i := 0; i < v.NumField(); i++ {
		f := v.Field(i)
		if f.Kind() != reflect.Interface && f.Kind() != reflect.Pointer {
			continue
		}
		if f.IsNil() {
			continue
		}
		if f.CanInterface() {
			if db, tls, ok := diagDriverDBHandleDepth(f.Interface(), depth+1); ok {
				return db, tls, true
			}
		}
	}
	return 0, nil, false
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
				state = diagSanitize(fmt.Sprintf("unavailable(panic:%v)", r))
			}
		}()
		rawErr := conn.Raw(func(driverConn any) error {
			if driverConn == nil {
				return fmt.Errorf("nil driver conn")
			}
			db, tls, ok := diagDriverDBHandle(driverConn)
			if !ok {
				return fmt.Errorf("modernc db handle not found under %T", driverConn)
			}
			txn := sqlite3.Xsqlite3_txn_state(tls, db, 0)
			auto := sqlite3.Xsqlite3_get_autocommit(tls, db)
			state = fmt.Sprintf("txn_state=%s autocommit=%d", diagTxnStateName(txn), auto)
			return nil
		})
		if rawErr != nil {
			state = diagSanitize("unavailable(" + rawErr.Error() + ")")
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
		return diagSanitize("conn-error(" + err.Error() + ")")
	}
	defer func() { _ = conn.Close() }()
	return diagTxnState(conn)
}

// diagTxWrites records the writes already executed in a diagnostic transaction
// so a failing step can report writes-before and the last write.
type diagTxWrites struct {
	count int
	last  string
}

func (w *diagTxWrites) note(kind, name string) {
	if w == nil {
		return
	}
	w.count++
	w.last = kind + " " + name
}

func (w *diagTxWrites) suffix() string {
	if w == nil || w.count == 0 {
		return "writes-before=0"
	}
	return fmt.Sprintf("writes-before=%d last-write=%q", w.count, w.last)
}

// DIAGNOSTIC: do not merge. Label an error returned by a statement issued
// directly on the pool, recording the pooled connection's transaction state.
func diagStepDB(name string, db *sql.DB, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("diag-step=%s txn=%s: %w", name, diagTxnStateFromDB(db), err)
}

// DIAGNOSTIC: do not merge. Like diagStepDB but also reports the writes already
// executed in the surrounding diagnostic transaction.
func diagStepDBW(name string, db *sql.DB, w *diagTxWrites, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("diag-step=%s txn=%s %s: %w", name, diagTxnStateFromDB(db), w.suffix(), err)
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

// DIAGNOSTIC: do not merge. Like diagStepTx but also reports the writes already
// executed in this transaction before the failing call.
func diagStepTxW(name string, w *diagTxWrites, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("diag-step=%s txn=in-tx %s: %w", name, w.suffix(), err)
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

// DIAGNOSTIC: do not merge. Per-open record of setInitBusyTimeout calls and
// connection-handle changes, keyed by the pool so concurrent openers (the
// diagnostic loop runs a writer opener alongside the probe opener) do not
// clobber each other. The begin labels read this record to explain a BUSY that
// arrives before the deadline.
type diagSetEvent struct {
	at        time.Time
	remaining time.Duration
	busyMS    int
	handle    uintptr
	hasHandle bool
	changed   bool
}

type diagOpenRecord struct {
	mu          sync.Mutex
	hasDeadline bool
	deadline    time.Time
	events      []diagSetEvent
	lastHandle  uintptr
	hasHandle   bool
	connChanges int
}

var diagOpenRecords sync.Map // key *sql.DB -> *diagOpenRecord

func diagRecord(db *sql.DB) *diagOpenRecord {
	if db == nil {
		return nil
	}
	if v, ok := diagOpenRecords.Load(db); ok {
		return v.(*diagOpenRecord)
	}
	rec := &diagOpenRecord{}
	actual, _ := diagOpenRecords.LoadOrStore(db, rec)
	return actual.(*diagOpenRecord)
}

func diagForget(db *sql.DB) {
	if db != nil {
		diagOpenRecords.Delete(db)
	}
}

func diagSetDeadline(db *sql.DB, deadline time.Time, bounded bool) {
	rec := diagRecord(db)
	if rec == nil {
		return
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	rec.hasDeadline = bounded
	rec.deadline = deadline
}

// diagConnHandle returns the modernc db handle of the pool's current
// connection without issuing SQL.
func diagConnHandle(db *sql.DB) (uintptr, bool) {
	if db == nil {
		return 0, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()
	conn, err := db.Conn(ctx)
	if err != nil {
		return 0, false
	}
	defer func() { _ = conn.Close() }()
	var handle uintptr
	var ok bool
	_ = conn.Raw(func(dc any) error {
		if h, _, hok := diagDriverDBHandle(dc); hok {
			handle, ok = h, true
		}
		return nil
	})
	return handle, ok
}

// diagNoteBusySet records one setInitBusyTimeout call: when it ran, the
// remaining budget it saw, the busy value it set, and the connection handle it
// ran on (a changed handle marks a pool replacement between steps).
func diagNoteBusySet(db *sql.DB, remaining time.Duration, busyMS int) {
	rec := diagRecord(db)
	if rec == nil {
		return
	}
	handle, hasHandle := diagConnHandle(db)
	rec.mu.Lock()
	defer rec.mu.Unlock()
	ev := diagSetEvent{at: time.Now(), remaining: remaining, busyMS: busyMS, handle: handle, hasHandle: hasHandle}
	if rec.hasHandle && hasHandle && handle != rec.lastHandle {
		ev.changed = true
		rec.connChanges++
	}
	if hasHandle {
		rec.lastHandle = handle
		rec.hasHandle = true
	}
	rec.events = append(rec.events, ev)
}

// diagProbeBusyAndHandle reads PRAGMA busy_timeout and the driver db handle on
// the same pooled connection. It runs before Begin, so no transaction is open.
func diagProbeBusyAndHandle(db *sql.DB) (busyMS int, handle uintptr, hasBusy, hasHandle bool) {
	if db == nil {
		return 0, 0, false, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()
	conn, err := db.Conn(ctx)
	if err != nil {
		return 0, 0, false, false
	}
	defer func() { _ = conn.Close() }()
	_ = conn.Raw(func(dc any) error {
		if h, _, ok := diagDriverDBHandle(dc); ok {
			handle, hasHandle = h, true
		}
		return nil
	})
	var busy int
	if err := conn.QueryRowContext(ctx, "PRAGMA busy_timeout").Scan(&busy); err == nil {
		busyMS, hasBusy = busy, true
	}
	return
}

// diagBeginProbe is the pre-Begin snapshot recorded at the two s.db.Begin()
// sites in verifyOwnerSchemas.
type diagBeginProbe struct {
	busyMS      int
	hasBusy     bool
	handle      uintptr
	hasHandle   bool
	remaining   time.Duration
	hasDeadline bool
	sameConn    bool
	lastSetAt   time.Time
	hasLastSet  bool
	lastBusyMS  int
	connChanges int
	history     string
}

func (p diagBeginProbe) busyText() string {
	if !p.hasBusy {
		return "n/a"
	}
	return strconv.Itoa(p.busyMS)
}

func (p diagBeginProbe) remainingText() string {
	if !p.hasDeadline {
		return "n/a"
	}
	return strconv.FormatInt(p.remaining.Milliseconds(), 10)
}

func (p diagBeginProbe) lastSetText() string {
	if !p.hasLastSet {
		return "none"
	}
	// Dash-separated wall time keeps the label free of ':' so the test's
	// diag-step histogram can capture the full label.
	return fmt.Sprintf("%s,%dms", p.lastSetAt.UTC().Format("15-04-05.000"), p.lastBusyMS)
}

func diagCaptureBeforeBegin(db *sql.DB) diagBeginProbe {
	var p diagBeginProbe
	if db == nil {
		return p
	}
	busy, handle, hasBusy, hasHandle := diagProbeBusyAndHandle(db)
	p.busyMS, p.hasBusy = busy, hasBusy
	p.handle, p.hasHandle = handle, hasHandle
	rec := diagRecord(db)
	if rec == nil {
		return p
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	p.hasDeadline = rec.hasDeadline
	p.connChanges = rec.connChanges
	if rec.hasDeadline {
		p.remaining = time.Until(rec.deadline)
	}
	if n := len(rec.events); n > 0 {
		last := rec.events[n-1]
		p.hasLastSet = true
		p.lastSetAt = last.at
		p.lastBusyMS = last.busyMS
		p.sameConn = p.hasHandle && rec.hasHandle && handle == rec.lastHandle
	}
	var sb strings.Builder
	for _, ev := range rec.events {
		mark := ""
		if ev.changed {
			mark = "!conn"
		}
		fmt.Fprintf(&sb, "%s@rem=%dms,busy=%dms,conn=0x%x%s; ",
			ev.at.UTC().Format("15-04-05.000"), ev.remaining.Milliseconds(), ev.busyMS, ev.handle, mark)
	}
	p.history = strings.TrimSpace(sb.String())
	if p.history == "" {
		p.history = "none"
	}
	return p
}

// diagBeginError labels a failed s.db.Begin() with the pre-Begin connection
// snapshot, the Begin wait, and the setInitBusyTimeout history.
func diagBeginError(name string, db *sql.DB, p diagBeginProbe, err error, waited time.Duration) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("diag-step=%s txn=%s busy_ms=%s remaining_ms=%s begin_wait_ms=%d same_conn=%t last_set=%s conn_changes=%d set_history=[%s] writes-before=0: %w",
		name, diagTxnStateFromDB(db), p.busyText(), p.remainingText(), waited.Milliseconds(), p.sameConn, p.lastSetText(), p.connChanges, p.history, err)
}
