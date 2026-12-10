package e2eutil

import (
	"context"
	"database/sql"
	"fmt"
	_ "modernc.org/sqlite"
	"net/url"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/internal/daemon/escalation"
)

// EscalationHistoryTable is supplied by the store owner, not a historical view.
const EscalationHistoryTable = escalation.HistoryTableName

// CapstoneBusyTimeout is how long every capstone reader and writer waits for
// another connection's SQLite lock before SQLITE_BUSY, the same contract as the
// escalation store's NewStore. A wait that races a writer must allow for it.
const CapstoneBusyTimeout = 5 * time.Second

// OpenCapstoneDB mirrors the busy-timeout contract of NewStore in
// internal/daemon/escalation/store.go for capstone and gate-unavailable test database access.
// MaxOpenConns(1) keeps queries on the connection configured by the PRAGMA;
// a fresh pooled connection would otherwise have no busy timeout.
func OpenCapstoneDB(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := OpenCapstoneWriter(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// OpenCapstoneWriter opens path for writing with the same busy-timeout contract
// as OpenCapstoneDB, but reports a setup error instead of calling t.Fatal. A
// delayed writer goroutine cannot safely call t.Fatal, and without this contract
// a writer that races the polling reader gets SQLITE_BUSY immediately: the
// default busy timeout is zero, so the write fails outright instead of waiting
// for the reader's short-lived lock.
func OpenCapstoneWriter(path string) (*sql.DB, error) {
	db, err := openCapstoneSQLite(path)
	if err != nil {
		return nil, err
	}
	if _, err := db.Exec(fmt.Sprintf("PRAGMA busy_timeout=%d", CapstoneBusyTimeout.Milliseconds())); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("setting capstone database busy timeout: %w", err)
	}
	return db, nil
}

// OpenCapstoneDBReadOnly opens path for reading WITHOUT the ability to create
// it. A test that waits for the escalation store must not be the component that
// brings that store into existence: the plugin creates <root>/.weft/daemon.db on
// its first escalation, and a reader that materializes an empty file first
// makes "the escalation store is not there yet" indistinguishable from "the
// store is there but empty", manufacturing a race the test then fails on.
//
// mode=ro makes the open fail on an absent file instead of creating one (see
// TestOpenCapstoneDBReadOnlyDoesNotCreateMissingFile). busy_timeout is carried
// in the DSN via modernc's _pragma parameter so every pooled connection gets it
// — a post-open PRAGMA cannot run on a file the open itself refused.
func OpenCapstoneDBReadOnly(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := openCapstoneDBReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// openCapstoneDBReadOnly is OpenCapstoneDBReadOnly for callers without a
// *testing.T (per-attempt reads inside a wait loop); the caller closes it.
func openCapstoneDBReadOnly(path string) (*sql.DB, error) {
	return openCapstoneSQLite(readOnlyCapstoneDSN(path))
}

// openCapstoneSQLite is the ONE sql.Open in the e2e helpers: every capstone
// reader and writer goes through it, so the single-connection discipline (and
// with it the busy timeout each opener installs) cannot be bypassed by a new
// helper.
func openCapstoneSQLite(dsn string) (*sql.DB, error) {
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	return db, nil
}

func readOnlyCapstoneDSN(path string) string {
	// Deliberately NOT immutable=1 (unlike the storage layer's read-only
	// opener): the writer may append before and during a wait, so the reader must
	// keep consulting the file and its WAL rather than cached content.
	return "file:" + (&url.URL{Path: path}).EscapedPath() + fmt.Sprintf("?mode=ro&_pragma=busy_timeout(%d)", CapstoneBusyTimeout.Milliseconds())
}

// capstoneEscalationWaitRetryable reports whether a read against daemon.db is
// worth retrying: the store may not exist yet (the plugin creates it lazily) or
// may exist before the history table is initialized. Everything else is a real error.
func capstoneEscalationWaitRetryable(err error) bool {
	return capstoneTableWaitRetryable(err, EscalationHistoryTable)
}

func capstoneTableWaitRetryable(err error, table string) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "no such table: "+table) ||
		strings.Contains(msg, "unable to open database file")
}

// waitCapstoneEscalationCount waits for the committed artifact, not task status.
// A reader opened through OpenCapstoneDBReadOnly keeps CapstoneBusyTimeout in the
// DSN (so both the initial open and every query carry it) and cannot create
// daemon.db. Before that, sql.Open + PRAGMA busy_timeout created an empty
// daemon.db whenever workerEscalationCreator.ensureStore had not lazily created
// it yet, so the test could manufacture a missing-table error itself.
// Retry an absent file and the missing table on the same connection: autocommit
// reads see committed schema/data. Stat-first cannot prove migration or
// insertion finished. The capstone allows 10s for lazy initialization and
// delivery. The busy timeout means one blocked query can exceed the 25ms poll
// interval by up to 5s; allow that overrun beyond the context deadline on driver
// paths that do not interrupt the busy handler promptly (roughly 15s total).
func WaitCapstoneEscalationCount(t *testing.T, db *sql.DB, taskID string, want int, timeout time.Duration) {
	t.Helper()
	if _, err := waitCapstoneEscalationCountObserved(db, EscalationHistoryTable, taskID, want, timeout, nil); err != nil {
		t.Fatal(err)
	}
}

// WaitCapstoneEscalationCountObserved exercises the wait algorithm against the
// independent synthetic escalations fixture used by the helper controls. It
// never reads the owner store; real-store callers use WaitCapstoneEscalationCount.
func WaitCapstoneEscalationCountObserved(db *sql.DB, taskID string, want int, timeout time.Duration, observe func(count int, err error)) (int, error) {
	return waitCapstoneEscalationCountObserved(db, "escalations", taskID, want, timeout, observe)
}

func waitCapstoneEscalationCountObserved(db *sql.DB, table, taskID string, want int, timeout time.Duration, observe func(count int, err error)) (int, error) {
	started := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	var count int
	var lastErr error
	failure := func(reason string) (int, error) {
		return count, fmt.Errorf("escalation wait %s: task_id=%q expected=%d last_count=%d count_valid=%t last_error=%v elapsed=%s timeout=%s", reason, taskID, want, count, lastErr == nil, lastErr, time.Since(started), timeout)
	}
	for {
		count = 0 // Scan errors must never reuse a previous observation's count.
		lastErr = db.QueryRowContext(ctx, "SELECT count(*) FROM "+table+" WHERE task_id=?", taskID).Scan(&count)
		if observe != nil {
			observe(count, lastErr)
		}
		if lastErr == nil && count == want { // Escalation wait success mutation target.
			return count, nil
		}
		if ctx.Err() != nil {
			return failure("timed out")
		}
		if lastErr != nil && !capstoneTableWaitRetryable(lastErr, table) {
			return failure("query failed")
		}
		if lastErr == nil && count > want {
			return failure("unexpected count")
		}
		timer := time.NewTimer(25 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return failure("timed out")
		case <-timer.C:
		}
	}
}
