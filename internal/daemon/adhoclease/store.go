package adhoclease

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	_ "modernc.org/sqlite"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/daemon/escalation/inboxschema"
	"wefthq.dev/weft/internal/daemon/sqliteuri"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

var (
	ErrConflict    = errors.New("ad hoc authority conflict")
	ErrUnavailable = errors.New("ad hoc authority unavailable")
)

// ErrorKindEffectRootMismatch is the typed refusal for opening a store whose
// pinned effect-lock root differs from the selected runtime root's physical
// effect-lock root.
const ErrorKindEffectRootMismatch = "adhoc_effect_root_mismatch"

// EffectRootMismatchError names both physical effect roots and the pinned
// runtime root the operator must select. It never suggests moving the pin.
type EffectRootMismatchError struct {
	Pinned  string
	Current string
}

func (e *EffectRootMismatchError) Error() string {
	return fmt.Sprintf("authority effect root differs from pinned locator: store is pinned to %s but opened with %s; run with WEFT_RUNTIME_DIR set to %s", e.Pinned, e.Current, e.PinnedRuntimeRoot())
}

func (e *EffectRootMismatchError) ReasonCode() string { return ErrorKindEffectRootMismatch }

// PinnedRuntimeRoot is the runtime root whose effect-lock directory is pinned.
func (e *EffectRootMismatchError) PinnedRuntimeRoot() string { return filepath.Dir(e.Pinned) }

// Config pins one host database and its native effect gate. Clock is instance
// local and immutable after Open; callbacks must be safe for concurrent use.
type Config struct {
	Path   string
	Layout runtimepath.Layout
	Now    func() time.Time
	// IssuerDirectory is required and supplied by host composition. The authority
	// never resolves HOME or chooses a default persistent state directory.
	IssuerDirectory     string
	verified            *issuerEnrollmentProof
	checkEnrollmentRoot bool
}

// Store owns a writer and optional pre-opened renewal connections. Healthy renewal uses
// only its conditional UPDATE. Unresolved continuity requires native validation
// before extension; neither path takes an effect lock or journals an ack.
type Store struct {
	db                    *sql.DB
	renewalDB             *sql.DB
	renewal               *sql.Conn
	authorityID, lockRoot string
	rootIdentity          os.FileInfo
	layout                runtimepath.Layout
	now                   func() time.Time
	continuity            *Continuity
	issuerDirectory       string
	quarantined           atomic.Bool
	continuityUnresolved  atomic.Bool
	validationOnce        sync.Once
	validationAdmission   chan struct{}
	validationEpoch       uint64                // protected by validationAdmission
	validationCause       error                 // attributed cause, never a retained context
	administrativeScope   *continuityScopeProof // administrative callback lifetime only
	closeOnce             sync.Once
	closeError            error
	testRecoveryCensus    *recoveryCensusProbe
}

// Open requires the production admission opener to have initialized marker 2.
// It pins the authority locator once; it cannot silently adopt another lock root.
func Open(ctx context.Context, cfg Config) (*Store, error) {
	if err := PrepareExistingIssuerProvenance(ctx, cfg); err != nil {
		return nil, err
	}
	var out *Store
	err := WithEnrollmentPreparation(ctx, cfg, nil, func(scoped context.Context) error {
		var err error
		out, err = openStore(scoped, cfg, false)
		return err
	})
	return out, err
}

func openStore(ctx context.Context, cfg Config, administrative bool) (*Store, error) {
	if cfg.verified != nil {
		if err := checkedContinuityIdentity(ctx, cfg.verified.continuity); err != nil {
			return nil, err
		}
	}
	if !filepath.IsAbs(cfg.IssuerDirectory) {
		return nil, daemonproto.AdhocReferenceFailure("adhoc_reference_bootstrap_required")
	}
	if !filepath.IsAbs(cfg.Path) || !filepath.IsAbs(cfg.Layout.Root) {
		return nil, errors.New("authority database path must be absolute")
	}
	physicalAttachment, err := filepath.EvalSymlinks(cfg.Path)
	if err != nil {
		return nil, err
	}
	placement := cfg
	placement.Path = physicalAttachment
	issuer, err := executor.CanonicalWorktreePath(cfg.IssuerDirectory)
	if err != nil {
		return nil, err
	}
	placement.IssuerDirectory = filepath.FromSlash(issuer)
	runtime, err := executor.CanonicalWorktreePath(cfg.Layout.Root)
	if err != nil {
		return nil, err
	}
	placement.Layout.Root = filepath.FromSlash(runtime)
	if err = ValidateIssuerPlacement(placement); err != nil {
		return nil, err
	}
	db, err := openVerifiedIssuerDB(ctx, connectionURI(cfg.Path, false))
	if err != nil {
		return nil, err
	}
	lockRoot := cfg.Layout.AdhocEffectLocks()
	var physical string
	var rootIdentity os.FileInfo
	// The existing source writer fences the complete runtime preparation, not
	// an observation followed by unguarded directory creation.
	err = withEnrollmentFilesystem(ctx, cfg, func() error {
		if e := runtimepath.EnsureRoot(cfg.Layout); e != nil {
			return e
		}
		if e := runtimepath.ValidateDescendant(cfg.Layout, lockRoot); e != nil {
			return e
		}
		if e := os.MkdirAll(lockRoot, 0700); e != nil {
			return e
		}
		var e error
		physical, e = filepath.EvalSymlinks(lockRoot)
		if e != nil {
			return e
		}
		rootIdentity, e = privateDirectory(physical)
		return e
	})
	if err != nil {
		return nil, errors.Join(err, db.Close())
	}
	s := &Store{db: db, lockRoot: physical, rootIdentity: rootIdentity, layout: cfg.Layout, now: cfg.Now}
	if administrative {
		s.administrativeScope, _ = ctx.Value(continuityScopeKey{}).(*continuityScopeProof)
		if s.administrativeScope == nil || !s.administrativeScope.active.Load() {
			return nil, errors.Join(continuityFailure(), db.Close())
		}
	}
	if s.now == nil {
		s.now = time.Now
	}
	if err = s.write(ctx, func(conn *sql.Conn) error {
		var version string
		if e := conn.QueryRowContext(ctx, "SELECT value FROM _dispatch_admission_meta WHERE key='schema_version'").Scan(&version); e != nil {
			return e
		}
		if version != "2" && version != "3" {
			return fmt.Errorf("unsupported dispatch admission schema marker %q", version)
		}
		if e := conn.QueryRowContext(ctx, "SELECT value FROM _dispatch_admission_meta WHERE key='authority_id'").Scan(&s.authorityID); e != nil {
			return e
		}
		if s.authorityID == "" {
			return ErrConflict
		}
		if cfg.verified != nil {
			head, e := checkedCommittedIssuer(ctx, conn, cfg.verified.continuity)
			if e != nil {
				return e
			}
			if head != cfg.verified.head {
				return continuityFailure()
			}
		}
		if _, e := checkedContinuityProvenance(ctx, conn, cfg.Path, s.authorityID); e != nil {
			return e
		}
		if _, e := conn.ExecContext(ctx, "INSERT INTO _dispatch_admission_meta(key,value) VALUES('adhoc_lock_root',?) ON CONFLICT(key) DO NOTHING", physical); e != nil {
			return e
		}
		parent := filepath.Dir(placement.IssuerDirectory)
		if _, e := conn.ExecContext(ctx, "INSERT INTO _dispatch_admission_meta(key,value) VALUES(?,?) ON CONFLICT(key) DO NOTHING", AuthorityRootKey, parent); e != nil {
			return e
		}
		// Another opener can have recorded a legacy store's first locator
		// since classification. Verify the winning row before committing.
		if administrative {
			if e := checkAuthorityRoot(ctx, conn, parent, true); e != nil {
				return e
			}
		}
		var pinned string
		if e := conn.QueryRowContext(ctx, "SELECT value FROM _dispatch_admission_meta WHERE key='adhoc_lock_root'").Scan(&pinned); e != nil {
			return e
		}
		if cfg.verified != nil {
			if e := checkedContinuityIdentity(ctx, cfg.verified.continuity); e != nil {
				return e
			}
		}
		if pinned != physical {
			return &EffectRootMismatchError{Pinned: pinned, Current: physical}
		}
		return nil
	}); err != nil {
		return nil, errors.Join(err, db.Close())
	}
	if err = s.openIssuer(ctx, cfg.Path, cfg.IssuerDirectory); err != nil {
		return nil, errors.Join(err, db.Close())
	}
	if administrative {
		return s, nil
	}
	if err = s.openRenewal(ctx, cfg.Path); err != nil {
		return nil, errors.Join(err, s.Close())
	}
	return s, nil
}

func (s *Store) openRenewal(ctx context.Context, path string) error {
	// The driver's busy wait does not promptly honor context cancellation.
	// Return contention immediately; the worker retries within confirmed authority.
	var err error
	s.renewalDB, err = sql.Open("sqlite", connectionURI(path, true))
	if err == nil {
		s.renewal, err = s.renewalDB.Conn(ctx)
	}
	if err == nil {
		err = verifyIssuerWAL(ctx, s.renewal)
		if err != nil {
			err = errors.Join(err, s.renewal.Close())
			s.renewal = nil
			err = inboxschema.CloseRejected(s.renewalDB, err)
			s.renewalDB = nil
		}
	}
	return err
}

func (s *Store) Close() error {
	s.closeOnce.Do(func() {
		var err error
		if s.renewal != nil {
			err = s.renewal.Close()
		}
		if s.renewalDB != nil {
			err = errors.Join(err, s.renewalDB.Close())
		}
		if s.db != nil {
			err = errors.Join(err, s.db.Close())
		}
		s.closeError = err
	})
	return s.closeError
}

func (s *Store) write(ctx context.Context, fn func(*sql.Conn) error) (err error) {
	ctx = borrowedContinuityContext(ctx, s)
	if s.continuity != nil {
		_, err = withContinuityValidation(ctx, continuityRequest{mode: continuityWrite, store: s, witness: s.continuity, kind: "authority_transition", mutate: fn})
		return err
	}
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, closeIssuerWriter(conn)) }()
	return withWriterConnection(ctx, conn, true, fn)
}

// withWriterConnection borrows a checked-out connection. Filesystem-only effects
// release their reservation with rollback; SQL mutations commit their changes.
func withWriterConnection(ctx context.Context, conn *sql.Conn, commit bool, fn func(*sql.Conn) error) (err error) {
	if _, err = conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			rollbackIssuerTransaction(ctx, conn, &err)
		}
	}()
	if err = escalation.CheckMaintenanceWriter(ctx, conn); err != nil {
		return err
	}
	if err = fn(conn); err != nil {
		return err
	}
	if commit {
		if _, err = conn.ExecContext(ctx, "COMMIT"); err != nil {
			return err
		}
		committed = true
	}
	return nil
}

func (s *Store) exec(ctx context.Context, query string, args ...any) (result sql.Result, err error) {
	err = s.write(ctx, func(conn *sql.Conn) error {
		var e error
		result, e = conn.ExecContext(ctx, query, args...)
		return e
	})
	return result, err
}

// GrantRequest contains admitted facts, not authority. Acquire verifies the
// persisted stamped admission before allocating any attempt or generation.
type GrantRequest struct {
	Admission    executor.RunAdmission
	SourceRoot   string
	TaskRef      string
	TTL, Cadence time.Duration
}

// Grant is a PRIVATE invocation capability; never publish its bearer binding.
// OwnerID is minted at grant and must accompany every authority/effect check.
type Grant struct {
	Run                                       executor.RunBinding
	AuthorityID, OwnerID, SourceRoot, TaskRef string
	TTL, Cadence                              time.Duration
}

func (g Grant) Binding() executor.LeaseBinding {
	return executor.LeaseBinding{Run: g.Run, ExecutionID: g.OwnerID, TaskID: g.TaskRef, Lease: g.Run.Lease}
}

func (s *Store) Acquire(ctx context.Context, req GrantRequest) (grant Grant, err error) {
	if err = req.Admission.Validate(); err != nil {
		return grant, err
	}
	if req.Admission.Placement != "adhoc" || req.Admission.DispatchedAt.IsZero() || req.TTL <= 0 || req.Cadence <= 0 || req.Cadence >= req.TTL || !filepath.IsAbs(req.SourceRoot) || filepath.Clean(req.SourceRoot) != req.SourceRoot {
		return grant, errors.New("grant requires stamped adhoc admission, canonical source and finite TTL/cadence")
	}
	physical, err := filepath.EvalSymlinks(req.SourceRoot)
	if err != nil || physical != req.SourceRoot {
		return grant, errors.New("grant source must be a canonical physical directory")
	}
	source, err := os.Stat(physical)
	if err != nil || !source.IsDir() {
		return grant, errors.New("grant source must be a directory")
	}
	if !outsideDirectory(physical, s.lockRoot) || !outsideDirectory(physical, s.issuerDirectory) {
		return grant, errors.New("effect root must be outside source directory")
	}
	var epochs int
	if err = s.db.QueryRowContext(ctx, "SELECT count(*) FROM adhoc_run_epochs WHERE run_id=?", req.Admission.RunID).Scan(&epochs); err != nil {
		return grant, err
	}
	err = s.withGate(ctx, req.Admission.RunID, epochs == 0, func() error {
		return s.write(ctx, func(conn *sql.Conn) error {
			var count int
			if e := conn.QueryRowContext(ctx, `SELECT count(*) FROM adhoc_issuer_epochs WHERE current=1 AND draining=1`).Scan(&count); e != nil {
				return e
			}
			if count != 0 {
				return referenceRecoveryRequired()
			}
			a := req.Admission
			if e := conn.QueryRowContext(ctx, `SELECT count(*) FROM dispatch_admissions WHERE run_id=? AND placement='adhoc' AND dispatched_at=? AND COALESCE(predecessor_run_id,'')=?`, a.RunID, timefmt.Format(a.DispatchedAt), a.PredecessorRunID).Scan(&count); e != nil {
				return e
			}
			if count != 1 {
				return ErrConflict
			}
			// Strict drain resolution: a new attempt of this run executes in the
			// same workspace, and a raw not_started row is not native no-start
			// proof (the observer records a proven no-start as drained).
			if e := conn.QueryRowContext(ctx, `SELECT
    (SELECT count(*) FROM adhoc_grants WHERE run_id=? AND state NOT IN `+GrantReleasedStatesSQL()+`) +
    (SELECT count(*) FROM adhoc_task_bindings b JOIN adhoc_grants g USING(lease_token) WHERE g.run_id=? AND b.phase<>'closed') +
    (SELECT count(*) FROM adhoc_execution_drains d JOIN adhoc_grants g USING(lease_token) WHERE g.run_id=? AND `+unresolvedDrainWhere(true)+`) +
    (SELECT count(*) FROM adhoc_operations WHERE run_id=? AND state IN ('pending','uncertain'))`, a.RunID, a.RunID, a.RunID, a.RunID).Scan(&count); e != nil {
				return e
			}
			if count != 0 {
				return ErrConflict
			}
			if _, e := conn.ExecContext(ctx, "INSERT INTO adhoc_run_epochs(run_id) VALUES(?) ON CONFLICT(run_id) DO NOTHING", a.RunID); e != nil {
				return e
			}
			var attempt, generation int64
			e := conn.QueryRowContext(ctx, `UPDATE adhoc_run_epochs SET attempt_counter=attempt_counter+1,generation_counter=generation_counter+1 WHERE run_id=? AND attempt_counter<? AND generation_counter<? RETURNING attempt_counter,generation_counter`, a.RunID, maxCounter, maxCounter-1).Scan(&attempt, &generation)
			if errors.Is(e, sql.ErrNoRows) {
				return ErrConflict
			}
			if e != nil {
				return e
			}
			if attempt <= 0 || generation <= 0 {
				return ErrConflict
			}
			grant = Grant{Run: executor.RunBinding{RunID: a.RunID, Attempt: uint64(attempt), DispatchedAt: a.DispatchedAt, Placement: a.Placement, PredecessorRunID: a.PredecessorRunID, Lease: executor.LeaseRef{Token: uuid.NewString(), Generation: fmt.Sprint(generation)}}, AuthorityID: s.authorityID, OwnerID: uuid.NewString(), SourceRoot: req.SourceRoot, TaskRef: req.TaskRef, TTL: req.TTL, Cadence: req.Cadence}
			state := "active"
			if req.TaskRef != "" {
				state = "acquiring"
			}
			now := s.now().UTC()
			_, e = conn.ExecContext(ctx, `INSERT INTO adhoc_grants(lease_token,authority_id,run_id,attempt,generation,owner_id,source_root,task_ref,state,granted_at,expires_at,ttl_ns,cadence_ns,issuer_epoch) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,(SELECT epoch FROM adhoc_issuer_epochs WHERE current=1))`, grant.Run.Lease.Token, s.authorityID, a.RunID, attempt, generation, grant.OwnerID, grant.SourceRoot, nullable(req.TaskRef), state, timefmt.Format(now), timefmt.Format(now.Add(req.TTL)), int64(req.TTL), int64(req.Cadence))
			return e
		})
	})
	if err != nil {
		return Grant{}, err
	}
	return grant, nil
}

const maxCounter = int64(^uint64(0) >> 1)

func nullable(value string) any {
	if value == "" {
		return nil
	}
	return value
}

func connectionURI(path string, renewal bool) string {
	query := "mode=rw&_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)"
	if renewal {
		query = "mode=rw&_pragma=foreign_keys(1)"
	}
	return sqliteuri.File(path, query)
}

// JournalModeError is a fatal initialization refusal for a writable issuer.
type JournalModeError struct{ Observed string }

func (e *JournalModeError) Error() string {
	return fmt.Sprintf("ad hoc issuer requires WAL for the source project's .weft/daemon.db (observed %q). Stop daemons and workers, back up the journal, then run weft adhoc enable-wal --root <absolute-source-root>.", e.Observed)
}

func (e *JournalModeError) ErrorKind() string { return "adhoc_issuer_journal_mode" }

func verifyIssuerWAL(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}) error {
	if err := inboxschema.CheckCatalog(ctx, q); err != nil {
		return err
	}
	var mode string
	if err := q.QueryRowContext(ctx, "PRAGMA main.journal_mode").Scan(&mode); err != nil {
		return fmt.Errorf("verify ad hoc issuer journal mode: %w", err)
	}
	if mode != "wal" {
		return &JournalModeError{Observed: mode}
	}
	return nil
}

func openVerifiedIssuerDB(ctx context.Context, dsn string) (*sql.DB, error) {
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	if err = verifyIssuerWAL(ctx, db); err != nil {
		return nil, inboxschema.CloseRejected(db, err)
	}
	return db, nil
}
