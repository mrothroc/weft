package admissionstore

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/daemon/escalation/inboxschema"
	"wefthq.dev/weft/internal/daemon/sqliteuri"
	"wefthq.dev/weft/internal/sqliteguard"
)

// journalTransaction admits the existing owned connection or a borrowed local
// transaction. Helpers must never open another connection while borrowing one.
type journalTransaction interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// contended types native write contention (reservationContended, the same
// classifier withFileEffect uses) as the store's retryable ErrEffectBusy: the
// bounded busy wait expired and the same admission key may be retried. Every
// other error, including a corrupt or read-only journal, keeps its own meaning.
func contended(err error) error {
	if err == nil || errors.Is(err, ErrEffectBusy) || !reservationContended(err) {
		return err
	}
	return errors.Join(ErrEffectBusy, err)
}

// reservationContended reports evidence that another owner held the journal:
// native SQLITE_BUSY/LOCKED, or sqliteguard's typed fact that the caller's
// deadline expired while the source reservation was held. A plain deadline is
// not contention.
func reservationContended(err error) bool {
	var held *sqliteguard.ReservationContentionError
	return sqliteguard.IsContention(err) || errors.As(err, &held)
}

func (s *Store) open(ctx context.Context, create bool) (*sql.DB, error) {
	if !filepath.IsAbs(s.path) {
		return nil, errors.New("admission journal requires an absolute path")
	}
	// #nosec G703 -- Selected admission journal path is derived from the project or runtime root at the pinned composition roots.
	info, statErr := os.Stat(s.path)
	fresh := errors.Is(statErr, os.ErrNotExist) || statErr == nil && info.Size() == 0
	if create {
		// #nosec G703 -- Parent of the selected admission journal path is derived from the project or runtime root at the pinned composition roots.
		if err := os.MkdirAll(filepath.Dir(s.path), 0700); err != nil {
			return nil, err
		}
	} else if _, err := os.Stat(s.path); err != nil { // #nosec G703 -- Selected admission journal path is derived from the project or runtime root at the pinned composition roots.
		if errors.Is(err, os.ErrNotExist) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	mode := "rw"
	if create {
		mode = "rwc"
	}
	// busy_timeout is set by the DSN on every connection: database/sql replaces
	// a connection the driver reports bad, and the WAL switch below discards
	// its own, so a one-shot setting would leave the replacement without one.
	db, err := sql.Open("sqlite", sqliteuri.File(s.path, "mode="+mode+"&_pragma=busy_timeout("+strconv.Itoa(s.busyTimeoutMillis())+")"))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	// Bootstrap must reach BEGIN IMMEDIATE before any catalog read. Its
	// writer fence checks the catalog on the reserved connection.
	if !create {
		if err := inboxschema.CheckCatalog(ctx, db); err != nil {
			return nil, inboxschema.CloseRejected(db, err)
		}
	}
	// Existing shared attachments retain their owner-selected journal mode.
	// Do not perform an autocommit mode change before the writer fence.
	if create && fresh {
		bounded, cancel := context.WithTimeout(ctx, sqliteguard.StoreBudget(5*time.Second))
		defer cancel()
		if err := sqliteguard.WithSourceWAL(bounded, db, func(ctx context.Context, c *sql.Conn) error {
			return escalation.CheckMaintenanceWriter(sqliteguard.OwnerReadContext(ctx), c)
		}); err != nil {
			return nil, errors.Join(err, db.Close())
		}
	}
	return db, nil
}

// walConnection also permits observing assignments without replacing the driver.
type walConnection interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func ensureWAL(ctx context.Context, db walConnection) error {
	var mode string
	if err := db.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&mode); err != nil {
		return err
	}
	if mode == "wal" {
		return nil
	}
	_, err := db.ExecContext(ctx, "PRAGMA journal_mode=WAL")
	return err
}

func (s *Store) immediate(ctx context.Context, fn func(*sql.Conn) error) (err error) {
	// immediate and immediateOn carry every write transaction, and withFileEffect
	// every file effect, so each write path reports contention through contended.
	db, err := s.open(ctx, true)
	if err != nil {
		return contended(err)
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	return immediateOn(ctx, db, fn)
}

// immediateOn borrows a handle while preserving the store's writer and cleanup
// contract. A legacy refusal retires the handle under a read lock.
func immediateOn(ctx context.Context, db *sql.DB, fn func(*sql.Conn) error) (err error) {
	defer func() {
		var legacy *inboxschema.LegacyEscalationSchemaError
		if errors.As(err, &legacy) {
			err = inboxschema.CloseRejected(db, err)
		}
		err = contended(err)
	}()
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, conn.Close()) }()
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return err
	}
	committed, commitIssued := false, false
	defer func() {
		if !committed {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
			defer cancel()
			_, rollbackErr := conn.ExecContext(cleanup, "ROLLBACK")
			switch {
			case rollbackErr == nil:
				// The transaction was still open, so nothing was committed.
			case commitIssued && sqliteguard.IsNoActiveTransaction(rollbackErr):
				// COMMIT failed after SQLite had ended the transaction: it may
				// have committed or rolled back, and nothing here can tell.
				err = errors.Join(ErrCommitOutcomeUnknown, err)
			case commitIssued:
				err = errors.Join(ErrCommitOutcomeUnknown, err, rollbackErr)
			case sqliteguard.IsNoActiveTransaction(rollbackErr):
				// COMMIT was never issued, so SQLite ended the transaction by
				// rolling it back (an interrupted write does this): the
				// failure is the one already in err.
			default:
				err = errors.Join(err, rollbackErr)
			}
		}
	}()
	if err := escalation.CheckMaintenanceWriter(ctx, conn); err != nil {
		return err
	}
	if err := fn(conn); err != nil {
		return err
	}
	// Commit point. The caller's deadline decides whether to commit only up to
	// here. COMMIT itself must not run under that context: modernc.org/sqlite
	// (v1.45.0 stmt.go:109-112) replaces a statement's result with ctx.Err()
	// whenever ctx fires during the exec, even after step returned
	// SQLITE_DONE, so a COMMIT that landed would report "deadline exceeded"
	// and the cleanup ROLLBACK would find no transaction.
	if err := ctx.Err(); err != nil {
		return err
	}
	commitCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), sqliteguard.StoreBudget(immediateCommitBudget))
	defer cancel()
	commitIssued = true
	if err := immediateCommit(commitCtx, conn); err != nil {
		return err
	}
	committed = true
	return nil
}

// immediateCommitBudget bounds a COMMIT that runs after the commit point,
// detached from the caller's cancellation. It covers a WAL append and fsync.
// sqliteguard.StoreBudget may replace it in a test binary only.
const immediateCommitBudget = 5 * time.Second

// defaultJournalBusyTimeoutMillis is the production SQLite busy wait in
// milliseconds. A test may shrink it through NewWithBusyTimeoutForTest so a
// deliberately held journal lock is classified as contention without waiting
// out the whole production bound. Production leaves it at 5000.
const defaultJournalBusyTimeoutMillis = 5000

// ErrCommitOutcomeUnknown reports a COMMIT that failed after SQLite had already
// ended the transaction, so the write may or may not have landed. Re-read the
// journal before retrying; never treat it as a clean failure.
var ErrCommitOutcomeUnknown = errors.New("admission journal commit outcome unknown; re-read the journal before retrying")

// immediateCommit runs the COMMIT of an immediate transaction. Tests replace it
// to act at the commit point.
var immediateCommit = func(ctx context.Context, conn *sql.Conn) error {
	_, err := conn.ExecContext(ctx, "COMMIT")
	return err
}

// withFileEffect uses the journal's native denial owner through lock-file
// creation. A first-use journal is created by this same opener, never by a
// second authority or a filesystem-only fence observation.
func (s *Store) withFileEffect(ctx context.Context, create bool, effect func() error) (err error) {
	db, err := s.open(ctx, create)
	if err != nil {
		return err
	}
	defer func() { err = inboxschema.CloseRejected(db, err) }()
	// A source reservation held by another owner can exhaust cleanup's deadline
	// before reaching the occurrence file lock. Report busy only on that
	// contention evidence and only if no file effect began; the caller's own
	// expiry stays a deadline, and a genuine owner refusal keeps its meaning.
	started := false
	err = sqliteguard.WithSourceFileEffect(ctx, db, func(ctx context.Context, c *sql.Conn) error { return escalation.CheckMaintenanceWriter(ctx, c) }, func() error { started = true; return effect() })
	var refusal *sqliteguard.MaintenanceError
	if !started && !errors.As(err, &refusal) && reservationContended(err) {
		return errors.Join(ErrEffectBusy, err)
	}
	return err
}
