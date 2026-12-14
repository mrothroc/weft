package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/sqliteguard"
	"wefthq.dev/weft/internal/sqliteguard/sqliteguardtest"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func closeInboxFixture(t *testing.T, c io.Closer) {
	t.Helper()
	if err := c.Close(); err != nil {
		t.Error(err)
	}
}

func TestInboxConnectionRestored(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.db.Exec("PRAGMA busy_timeout=4321"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := escalation.WithInboxBudget(t.Context())
	defer cancel()
	for _, rollback := range []bool{true, false} {
		tx, err := beginStoreTx(ctx, s.db, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err = tx.refuseWrites(ctx); err != nil {
			t.Fatal(err)
		}
		var wait int
		if err = tx.QueryRowContext(ctx, "PRAGMA busy_timeout").Scan(&wait); err != nil || wait != 0 {
			t.Fatalf("timeout %d: %v", wait, err)
		}
		if rollback {
			err = tx.Rollback()
		} else {
			err = tx.Commit()
		}
		if err != nil {
			t.Fatal(err)
		}
		sqliteguardtest.RequirePragmas(t, s.db, map[string]int{"busy_timeout": 4321, "query_only": 0})
	}
	sqliteguardtest.ReplacePooledConnection(t, s.db)
	sqliteguardtest.RequirePragmas(t, s.db, map[string]int{"busy_timeout": 5000, "foreign_keys": 1})
}

func TestInboxOutboxWriterContention(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.db.Exec(`INSERT INTO pending_escalations VALUES('pause','task','/repo',1,'{}','2026-10-01T00:00:00.000000000Z',NULL)`); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", s.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer closeInboxFixture(t, db)
	lock, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := lock.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
			t.Error(err)
		}
	}()
	if _, err = lock.Exec("UPDATE pending_escalations SET pause_id=pause_id"); err != nil {
		t.Fatal(err)
	}
	calls := 0
	callback := func(storage.PendingEscalation) error { calls++; return nil }
	ctx, cancel := context.WithTimeout(t.Context(), 400*time.Millisecond)
	defer cancel()
	err = s.DeliverPendingEscalation(ctx, "pause", callback)
	var busy *escalation.DecisionInboxBusyError
	if !errors.As(err, &busy) || busy.Store != inboxOutbox || busy.RemainingBudgetMS != 0 || ctx.Err() != nil || calls != 0 {
		t.Fatalf("delivery %v parent %v calls %d", err, ctx.Err(), calls)
	}
	sqliteguardtest.RequirePragmas(t, s.db, map[string]int{"busy_timeout": 5000})
	marked, done := escalation.WithInboxBudget(t.Context())
	defer done()
	err = s.WithTx(marked, func(storage.Store) error { t.Fatal("unexpected writer"); return nil })
	if !errors.As(err, &busy) || busy.Store != inboxSDLC {
		t.Fatalf("marked writer: %v", err)
	}
	if err = lock.Rollback(); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err = s.DeliverPendingEscalation(t.Context(), "pause", callback); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 1 {
		t.Fatalf("calls=%d", calls)
	}
}

func TestInboxColdSDLC(t *testing.T) {
	s := newTestStore(t)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", s.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer closeInboxFixture(t, db)
	db.SetMaxOpenConns(1)
	if _, err = db.Exec("PRAGMA journal_mode=DELETE; BEGIN EXCLUSIVE"); err != nil {
		t.Fatal(err)
	}
	active := true
	defer func() {
		if active {
			if _, err := db.Exec("ROLLBACK"); err != nil {
				t.Error(err)
			}
		}
	}()
	parent, stop := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer stop()
	ctx, cancel := escalation.WithInboxBudget(parent)
	defer cancel()
	opened, err := NewWithContext(ctx, s.dbPath, s.projectRoot, false)
	var busy *escalation.DecisionInboxBusyError
	if opened != nil || !errors.As(err, &busy) || busy.Store != inboxSDLC || parent.Err() != nil {
		t.Fatalf("exclusive cold open: %v, parent %v", err, parent.Err())
	}
	if _, err = db.Exec("ROLLBACK"); err != nil {
		t.Fatal(err)
	}
	active = false
	retry, done := escalation.WithInboxBudget(t.Context())
	defer done()
	opened, err = NewWithContext(retry, s.dbPath, s.projectRoot, false)
	if err != nil {
		t.Fatal(err)
	}
	defer closeInboxFixture(t, opened)
	sqliteguardtest.RequirePragmas(t, opened.db, map[string]int{"busy_timeout": 5000, "foreign_keys": 1})
}

// TestInboxOpenInitializationContentionIsBusy proves a contended initializing
// BEGIN IMMEDIATE during an inbox-budgeted open stays a typed busy refusal.
// A foreign WAL writer holds the SDLC write lock, so reads succeed and the open
// reaches the initializing BEGIN, but the writer reservation cannot be taken.
// The sqliteguard retry then exhausts the inbox budget and reports a wrapped
// context.DeadlineExceeded; NewWithContext must classify that as
// *escalation.DecisionInboxBusyError, not a plain error.
func TestInboxOpenInitializationContentionIsBusy(t *testing.T) {
	s := newTestStore(t)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	writer, err := sql.Open("sqlite", s.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer closeInboxFixture(t, writer)
	writer.SetMaxOpenConns(1) // BEGIN and the write must share one connection.
	if _, err = writer.Exec("BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	if _, err = writer.Exec("UPDATE _weft_meta SET value=value WHERE key='schema_version'"); err != nil {
		t.Fatal(err)
	}
	active := true
	defer func() {
		if active {
			if _, err := writer.Exec("ROLLBACK"); err != nil {
				t.Error(err)
			}
		}
	}()
	parent, stop := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer stop()
	ctx, cancel := escalation.WithInboxBudget(parent)
	defer cancel()
	// Count the initializing BEGIN attempts without replacing them: returning
	// nil lets the real BEGIN IMMEDIATE run against the held writer lock.
	var attempts atomic.Int32
	restore := sqliteguard.SetInitializationBeginHookForTest(func() error {
		attempts.Add(1)
		return nil
	})
	t.Cleanup(restore)
	opened, err := NewWithContext(ctx, s.dbPath, s.projectRoot, false)
	var busy *escalation.DecisionInboxBusyError
	if opened != nil || !errors.As(err, &busy) || busy.Store != inboxSDLC || busy.RemainingBudgetMS < 0 || parent.Err() != nil {
		t.Fatalf("contended initialization open: %v, parent %v", err, parent.Err())
	}
	// A busy refusal that never reached the initializing BEGIN would prove
	// nothing about the retry path; require the operation in the error chain.
	if attempts.Load() == 0 {
		t.Fatalf("open never attempted the initializing BEGIN")
	}
	if !chainMentions(err, "initializing BEGIN IMMEDIATE") {
		t.Fatalf("open did not reach the initializing BEGIN: %v", err)
	}
	if _, err = writer.Exec("ROLLBACK"); err != nil {
		t.Fatal(err)
	}
	active = false
	retry, done := escalation.WithInboxBudget(t.Context())
	defer done()
	opened, err = NewWithContext(retry, s.dbPath, s.projectRoot, false)
	if err != nil {
		t.Fatal(err)
	}
	defer closeInboxFixture(t, opened)
	sqliteguardtest.RequirePragmas(t, opened.db, map[string]int{"busy_timeout": 5000, "foreign_keys": 1})
}

// chainMentions reports whether any error in err's unwrap chain carries want in
// its message. DecisionInboxBusyError hides its cause from Error(), so a caller
// proving an operation was reached must walk Unwrap rather than match err.Error().
func chainMentions(err error, want string) bool {
	for e := err; e != nil; e = errors.Unwrap(e) {
		if strings.Contains(e.Error(), want) {
			return true
		}
	}
	return false
}

type inboxLockedQuery struct {
	*sql.DB
	locked    *sql.DB
	statement string
}

func (q inboxLockedQuery) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	if strings.Contains(query, q.statement) {
		return q.locked.QueryRowContext(ctx, "SELECT name FROM sqlite_schema")
	}
	return q.DB.QueryRowContext(ctx, query, args...)
}

func TestInboxSDLCPreflight(t *testing.T) {
	s := newTestStore(t)
	path := s.dbPath + ".locked"
	holder, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer closeInboxFixture(t, holder)
	if _, err = holder.Exec("BEGIN EXCLUSIVE"); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := holder.Exec("ROLLBACK"); err != nil {
			t.Error(err)
		}
	}()
	locked, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer closeInboxFixture(t, locked)
	for _, stmt := range []string{"FROM decision_migration_control WHERE singleton", "SELECT CAST(value AS INTEGER)<71"} {
		if strings.HasPrefix(stmt, "SELECT CAST") {
			if _, err = s.db.ExecContext(sqliteguard.OwnerReadContext(t.Context()), "DELETE FROM decision_migration_control"); err != nil {
				t.Fatal(err)
			}
		}
		err = checkDecisionMigrationOpenOn(t.Context(), inboxLockedQuery{s.db, locked, stmt})
		if !sqliteguard.IsContention(err) {
			t.Fatalf("lost evidence at %s: %v", stmt, err)
		}
	}
	var refused *sqliteguard.MaintenanceError
	if err = checkDecisionMigrationOpenOn(t.Context(), s.db); !errors.As(err, &refused) {
		t.Fatalf("missing metadata: %v", err)
	}
}
