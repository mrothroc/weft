package admissionstore

import (
	"context"
	"database/sql"
	"errors"
	"os"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/adhoclease/enrollmentlock"
	"wefthq.dev/weft/internal/sqliteguard"
)

var errAdhocBootstrapEmpty = errors.New("ad hoc bootstrap has no committed state")

// Only the initial locator probe can select guarded initialization on busy.
// After a successful probe the first plain administrative eligibility read
// may join an existing owner solely to verify completed enrollment. Identity
// lookup, cleanup, rotation, callbacks and later reads cannot select this path.
type adhocBootstrapProbeError struct{ cause error }

func (e *adhocBootstrapProbeError) Error() string { return e.cause.Error() }
func (e *adhocBootstrapProbeError) Unwrap() error { return e.cause }

func adhocBootstrapCandidate(err error) bool {
	remaining, candidates := 256, 0
	var visit func(error) bool
	visit = func(e error) bool {
		remaining--
		if e == nil || remaining < 0 {
			return false
		}
		if e == errAdhocBootstrapEmpty {
			candidates++
			return true
		}
		if probe, ok := e.(*adhocBootstrapProbeError); ok {
			// SQLite returns its coded error directly. Do not qualify an
			// unknown sibling by finding a busy error somewhere inside it.
			coded, ok := probe.cause.(interface{ Code() int })
			if !ok || coded.Code() != 5 && coded.Code() != 261 {
				return false
			}
			candidates++
			return true
		}
		if joined, ok := e.(interface{ Unwrap() []error }); ok {
			children := joined.Unwrap()
			if len(children) == 0 {
				return false
			}
			for _, child := range children {
				if !visit(child) {
					return false
				}
			}
			return true
		}
		return false
	}
	return visit(err) && candidates == 1
}

// Read all emptiness evidence on the caller's snapshot, including SQLite's
// header-only image after WAL publication. No committed object is repairable.
func adhocJournalEmpty(ctx context.Context, q journalTransaction) (bool, error) {
	var objects, pages, free, version, application int
	err := q.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM sqlite_master), page_count, freelist_count, user_version, application_id
		FROM pragma_page_count, pragma_freelist_count, pragma_user_version, pragma_application_id`).Scan(&objects, &pages, &free, &version, &application)
	return objects == 0 && pages <= 1 && free == 0 && version == 0 && application == 0, err
}

func (s *Store) checkAdhocIdentity(identity os.FileInfo) error {
	if err := s.validateAdhocJournal(); err != nil {
		return err
	}
	current, err := os.Lstat(s.path)
	if err != nil || !os.SameFile(identity, current) {
		return daemonproto.AdhocReferenceFailure("adhoc_reference_journal_rollback")
	}
	return nil
}

// The creator and qualifying loser share the trusted initializer, but the
// administrative port first proves emptiness or complete existing state under
// the same fenced writer. Complete healthy state has no logical write.
func (s *Store) initializeAdhocAttached(ctx context.Context, identity os.FileInfo) (*sql.DB, error) {
	if err := adhoclease.CheckEnrollmentOwnership(ctx, s.path); err != nil {
		return nil, err
	}
	if err := s.checkAdhocIdentity(identity); err != nil {
		return nil, err
	}
	db, err := s.open(ctx, true)
	if err != nil {
		return nil, err
	}
	db.SetMaxIdleConns(1)
	err = immediateOn(ctx, db, func(conn *sql.Conn) error {
		if err := s.checkAdhocIdentity(identity); err != nil {
			return err
		}
		empty, err := adhocJournalEmpty(ctx, conn)
		if err != nil {
			return err
		}
		if empty {
			return initialize(ctx, conn, s.path)
		}
		ready, err := schemaReady(ctx, conn)
		if err != nil || !ready {
			return adhocEnrollmentRecovery(err)
		}
		authority, err := readAuthority(ctx, conn)
		if err != nil || !daemonproto.ValidLifecycleID(authority) {
			return adhocEnrollmentRecovery(err)
		}
		return nil
	})
	if err == nil {
		err = s.checkAdhocIdentity(identity)
	}
	if err != nil {
		return nil, errors.Join(err, db.Close())
	}
	return db, nil
}

func adhocEnrollmentRecovery(cause error) error {
	return errors.Join(daemonproto.ErrorWithKind("CONFLICT", "ad hoc enrollment requires separate recovery", "adhoc_enrollment_recovery_required"), cause)
}

// Classify after all deferred closes. Preserve owner integrity kinds over a
// transient sibling, and retain the complete cause tree for internal evidence.
func adhocEnrollmentError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, enrollmentlock.ErrIntegrity) {
		return adhocEnrollmentRecovery(err)
	}
	var typed error
	var recovery, missing bool
	remaining := 256
	var visit func(error)
	visit = func(e error) {
		if e == nil || remaining <= 0 {
			return
		}
		remaining--
		if kind, ok := e.(interface{ ErrorKind() string }); ok && kind.ErrorKind() != "adhoc_enrollment_unavailable" {
			if typed == nil {
				typed = e
			}
		}
		if e == sql.ErrNoRows {
			recovery = true
		}
		if e == ErrNotFound || e == errAdhocBootstrapEmpty {
			missing = true
		}
		if coded, ok := e.(interface{ Code() int }); ok {
			switch coded.Code() & 255 {
			case 1, 11, 26:
				recovery = true
			}
		}
		if fence, ok := e.(*sqliteguard.MaintenanceError); ok && fence.Reason != "writer_blocked" {
			recovery = true
		}
		switch wrapped := e.(type) {
		case interface{ Unwrap() []error }:
			for _, child := range wrapped.Unwrap() {
				visit(child)
			}
		case interface{ Unwrap() error }:
			visit(wrapped.Unwrap())
		}
	}
	visit(err)
	if typed != nil {
		return errors.Join(typed, err)
	}
	if recovery {
		return adhocEnrollmentRecovery(err)
	}
	if missing {
		return errors.Join(daemonproto.ErrorWithKind("NOT_FOUND", "no enrolled ad hoc issuer", "adhoc_enrollment_missing"), err)
	}
	return errors.Join(daemonproto.ErrorWithKind("INTERNAL", "ad hoc enrollment unavailable", "adhoc_enrollment_unavailable"), err)
}
