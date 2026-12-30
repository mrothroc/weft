// Package poolstore owns host pool-run and lease records in the project daemon.db.
package poolstore

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"wefthq.dev/weft/core/apperrors"
	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/daemon/escalation/inboxschema"
	"wefthq.dev/weft/internal/daemon/sqliteuri"
	"wefthq.dev/weft/internal/sqliteguard"
)

var (
	ErrInvalid     = apperrors.ErrInvalid
	ErrNotFound    = apperrors.ErrNotFound
	ErrConflict    = apperrors.ErrConflict
	ErrUnavailable = apperrors.ErrServiceUnavailable
	ErrBusy        = errors.New("pool store busy")
	ErrExpired     = errors.New("pool grant expired")
	ErrStaleGrant  = errors.New("stale pool grant")
)

const writerTimeout = 5 * time.Second

type Store struct {
	db   *sql.DB
	now  func() time.Time
	root string
}

// CommitUnknownError means SQLite did not confirm a commit. Retry with the
// same request and operation key to recover the committed response, if any.
type CommitUnknownError struct{ Err error }

func (e *CommitUnknownError) Error() string { return "pool commit outcome unknown: " + e.Err.Error() }
func (e *CommitUnknownError) Unwrap() error { return e.Err }

// Open initializes or validates the pool catalog in the canonical project's
// daemon.db. A nil clock selects time.Now.
func Open(ctx context.Context, canonicalRoot string, now func() time.Time) (*Store, error) {
	if !filepath.IsAbs(canonicalRoot) {
		return nil, fmt.Errorf("%w: pool store requires an absolute canonical project root", ErrInvalid)
	}
	root, err := filepath.EvalSymlinks(canonicalRoot)
	if err != nil {
		return nil, fmt.Errorf("resolve pool project root: %w", err)
	}
	if root != canonicalRoot {
		return nil, fmt.Errorf("%w: pool project root is not canonical", ErrInvalid)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	path := filepath.Join(root, ".weft", "daemon.db")
	// #nosec G703 -- The composition root supplies the canonical project root.
	info, err := os.Stat(path)
	mode := "rw"
	fresh := false
	switch {
	case errors.Is(err, os.ErrNotExist):
		mode, fresh = "rwc", true
		// #nosec G703 -- The composition root supplies the canonical project root.
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			return nil, err
		}
	case err != nil:
		return nil, err
	default:
		fresh = info.Size() == 0
	}

	bounded, cancel := context.WithTimeout(ctx, writerTimeout)
	defer cancel()
	if err := retryBusy(bounded, func() error { return inboxschema.Probe(bounded, path, 0) }); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", sqliteuri.File(path, "mode="+mode+"&_pragma=busy_timeout(0)&_pragma=foreign_keys(1)"))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if now == nil {
		now = time.Now
	}
	s := &Store{db: db, now: now, root: root}

	if fresh {
		// Shared files keep the journal mode selected by their existing owner.
		err := sqliteguard.WithSourceWAL(bounded, db, func(ctx context.Context, conn *sql.Conn) error {
			return escalation.CheckMaintenanceWriter(sqliteguard.OwnerReadContext(ctx), conn)
		})
		if err != nil {
			if sqliteguard.IsContention(err) {
				err = errors.Join(ErrBusy, err)
			}
			return nil, errors.Join(err, db.Close())
		}
	}
	if err := s.immediate(bounded, initialize); err != nil {
		return nil, errors.Join(err, db.Close())
	}
	return s, nil
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) immediate(ctx context.Context, fn func(context.Context, *sql.Conn) error) error {
	return s.immediateWithin(ctx, writerTimeout, fn)
}

// immediateWithin is immediate with the writer bound supplied by the caller.
// PruneWorktree needs a bound wider than writerTimeout because its Remove
// callback runs inside the transaction under the caller's own budget.
func (s *Store) immediateWithin(ctx context.Context, bound time.Duration, fn func(context.Context, *sql.Conn) error) error {
	bounded, cancel := context.WithTimeout(ctx, bound)
	defer cancel()
	return retryBusy(bounded, func() error { return s.writeAttempt(bounded, fn) })
}

// A whole attempt can be retried after typed contention only if rollback
// succeeded. A COMMIT that reports BUSY keeps the transaction active.
func (s *Store) writeAttempt(ctx context.Context, fn func(context.Context, *sql.Conn) error) (err error) {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	if _, err = conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return err
	}
	committed := false
	defer func() {
		if committed {
			return
		}
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		if _, rollbackErr := conn.ExecContext(cleanup, "ROLLBACK"); rollbackErr != nil {
			// Never return a potentially active transaction to the pool.
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
			err = &writeCleanupError{errors.Join(err, rollbackErr)}
		}
	}()
	if err := escalation.CheckMaintenanceWriter(ctx, conn); err != nil {
		return err
	}
	if err := fn(ctx, conn); err != nil {
		return err
	}
	err = retryBusy(ctx, func() error {
		_, err := conn.ExecContext(ctx, "COMMIT")
		return err
	})
	if err != nil {
		if errors.Is(err, ErrBusy) {
			return err
		}
		return &CommitUnknownError{Err: err}
	}
	committed = true
	return nil
}

type writeCleanupError struct{ error }

func (e *writeCleanupError) Unwrap() error { return e.error }

func retryBusy(ctx context.Context, attempt func() error) error {
	var contention error
	for {
		if err := ctx.Err(); err != nil {
			if contention != nil {
				return errors.Join(ErrBusy, err, contention)
			}
			return err
		}
		err := attempt()
		var uncertain *CommitUnknownError
		var cleanup *writeCleanupError
		if errors.Is(err, ErrBusy) || errors.As(err, &uncertain) || errors.As(err, &cleanup) {
			return err
		}
		// A deadline that expires inside a retry is still the observed contention's
		// outcome, whether the driver reports it as the context error or an interrupt.
		if ctxErr := ctx.Err(); err != nil && ctxErr != nil && contention != nil {
			return errors.Join(ErrBusy, ctxErr, contention, err)
		}
		if !sqliteguard.IsContention(err) {
			return err
		}
		contention = err
		timer := time.NewTimer(2 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return errors.Join(ErrBusy, ctx.Err(), contention)
		case <-timer.C:
		}
	}
}
