package adhoclease

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"sync/atomic"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/adhoclease/enrollmentlock"
	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/daemon/sqliteuri"
)

type enrollmentPreparationKey struct{}
type enrollmentPreparation struct {
	path, directory string
	original        []byte
	active          atomic.Bool
}

func preparedEnrollment(ctx context.Context, cfg Config) *enrollmentPreparation {
	p, _ := ctx.Value(enrollmentPreparationKey{}).(*enrollmentPreparation)
	if p == nil || !p.active.Load() || p.path != cfg.Path || p.directory != cfg.IssuerDirectory {
		return nil
	}
	return p
}

// WithEnrollmentPreparation retains the existing pending enrollment before any
// directory effect. The optional parent creator runs under the native source
// writer; accept receives only a scoped reference to that original receipt.
// It grants no recovery, grant, settlement or acknowledgment authority.
func WithEnrollmentPreparation(ctx context.Context, cfg Config, parent func() error, accept func(context.Context) error) (err error) {
	if accept == nil {
		return enrollmentRecovery()
	}
	if err = ValidateIssuerPlacement(cfg); err != nil {
		return err
	}
	if p := preparedEnrollment(ctx, cfg); p != nil {
		return accept(ctx)
	}
	eligible, err := EnrollmentEligible(ctx, cfg)
	var pending *issuerRecoveryStateError
	if err != nil && (!errors.As(err, &pending) || pending.state != "ENROLLING") {
		return err
	}
	if err == nil && !eligible {
		return accept(ctx)
	}

	if enrollmentOwner(ctx, cfg) == nil {
		var finish func() error
		ctx, finish, err = startEnrollmentActivity(ctx, cfg)
		if err != nil {
			return err
		}
		defer func() { err = errors.Join(err, finish()) }()
		if eligible {
			eligible, err = EnrollmentEligible(ctx, cfg)
			if err != nil {
				return err
			}
			if !eligible {
				return accept(ctx)
			}
		}
		if err == nil && eligible {
			if e := enrollmentlock.CheckExisting(cfg.Path); errors.Is(e, os.ErrNotExist) {
				if e = enrollmentlock.Provision(cfg.Path); e != nil {
					return e
				}
			} else if e != nil {
				return e
			}
		}
	}
	owner, ownerErr := acquireEnrollmentOwner(ctx, cfg)
	if ownerErr != nil {
		return errors.Join(enrollmentRecovery(), ownerErr)
	}
	defer owner.close()
	ctx = owner.context
	eligible, err = EnrollmentEligible(ctx, cfg)
	var resume []originEnrollment
	var state *issuerRecoveryStateError
	if errors.As(err, &state) && state.state == "ENROLLING" {
		// A configuration handoff may have ended the original callback while
		// retaining its pending receipt. Only its source/issuer/operator proof
		// may reconstruct that scope; observation and M0 never adopt it.
		var record *originEnrollment
		var raw []byte
		record, raw, err = readEnrollmentResume(ctx, cfg)
		if err != nil {
			return err
		}
		if record == nil {
			return enrollmentRecovery()
		}
		resume = append(resume, *record)
		p := &enrollmentPreparation{path: cfg.Path, directory: cfg.IssuerDirectory, original: raw}
		p.active.Store(true)
		defer p.active.Store(false)
		ctx = context.WithValue(ctx, enrollmentPreparationKey{}, p)
		eligible, err = EnrollmentEligible(ctx, cfg)
	}
	if err != nil {
		return err
	}
	if !eligible {
		return accept(ctx)
	}
	if err = owner.lease.Sync(); err != nil {
		return err
	}
	if len(resume) == 0 {
		if _, e := os.Lstat(cfg.IssuerDirectory); e == nil {
			return enrollmentRecovery()
		} else if !errors.Is(e, os.ErrNotExist) {
			return e
		}
	}
	if err = validateEnrollmentDirectory(cfg.IssuerDirectory, resume...); err != nil {
		return err
	}
	// This phase already distinguishes native SQLite contention. Name that
	// retryable refusal without retrying, adopting a receipt, or extending the
	// classification to the later filesystem/continuity handoff. Classify after
	// db.Close so an independent hard cleanup failure defeats transience.
	preparing := true
	defer func() {
		if preparing && err != nil {
			failure := classifyStoreFailure(ctx, err)
			if failure.kind == "transient" && failure.category == "store_busy" {
				err = errors.Join(daemonproto.ErrorWithKind("CONFLICT", "ad hoc enrollment preparation is busy; retry enrollment", "adhoc_enrollment_preparation_busy"), err)
			}
		}
	}()
	db, err := openVerifiedIssuerDB(ctx, sqliteuri.File(cfg.Path, "mode=rw&_pragma=busy_timeout(0)"))
	if err != nil {
		return err
	}
	db.SetMaxOpenConns(1)
	defer func() { err = errors.Join(err, db.Close()) }()
	var identity string
	if err = db.QueryRowContext(ctx, `SELECT value FROM _dispatch_admission_meta WHERE key='authority_id'`).Scan(&identity); err != nil {
		return err
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	source := &Store{db: db, authorityID: identity, now: now}
	_, raw, err := source.prepareIssuerEnrollment(ctx, cfg.Path)
	if err != nil {
		return err
	}
	preparing = false
	if parent != nil {
		if err = source.write(ctx, func(*sql.Conn) error { return parent() }); err != nil {
			return err
		}
	}
	p := &enrollmentPreparation{path: cfg.Path, directory: cfg.IssuerDirectory, original: raw}
	p.active.Store(true)
	defer p.active.Store(false)
	return accept(context.WithValue(ctx, enrollmentPreparationKey{}, p))
}

type enrollmentReaderKey struct{}

// enrollmentReader pins one physical read-only connection for an actual-use
// bootstrap span. active clears before close so a later borrow falls back.
type enrollmentReader struct {
	path     string
	db       *sql.DB
	conn     *sql.Conn
	active   atomic.Bool
	closing  atomic.Bool
	closeErr error
}

func (r *enrollmentReader) close() error {
	if r == nil {
		return nil
	}
	if r.closing.CompareAndSwap(false, true) {
		r.active.Store(false)
		r.closeErr = errors.Join(r.conn.Close(), r.db.Close())
	}
	return r.closeErr
}

func retainedEnrollmentReader(ctx context.Context, path string) *enrollmentReader {
	r, _ := ctx.Value(enrollmentReaderKey{}).(*enrollmentReader)
	if r == nil || r.path != path || !r.active.Load() {
		return nil
	}
	return r
}

// RetainEnrollmentReader opens exactly one wait-enabled read-only physical
// connection and installs it in the returned context. The schema read attaches
// the WAL index immediately, so the first borrower cannot meet a rebuild in the
// old provenance/eligibility gap. It adds no busy_timeout beyond the existing
// actual-use 5000 policy and leaves no read transaction open.
func RetainEnrollmentReader(ctx context.Context, path string) (context.Context, func() error, error) {
	if retainedEnrollmentReader(ctx, path) != nil {
		return ctx, func() error { return nil }, nil
	}
	db, err := sql.Open("sqlite", sqliteuri.File(path, "mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(5000)"))
	if err != nil {
		return ctx, nil, err
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	conn, err := db.Conn(ctx)
	if err != nil {
		return ctx, nil, errors.Join(err, db.Close())
	}
	r := &enrollmentReader{path: path, db: db, conn: conn}
	r.active.Store(true)
	var attached int
	if attachErr := conn.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master`).Scan(&attached); attachErr != nil {
		if busy := classifyRetainedBusy(attachErr); busy != nil {
			return ctx, nil, errors.Join(busy, attachErr, r.close())
		}
		// A pre-enrollment or foreign image may not be a database yet; keep the
		// attachment and let the caller classify the state.
	}
	return context.WithValue(ctx, enrollmentReaderKey{}, r), r.close, nil
}

// classifyRetainedBusy types a bounded SQLITE_BUSY (5) from the retained
// actual-use reader. 261 remains the unclassified defect the fix removes.
func classifyRetainedBusy(err error) error {
	var coded interface{ Code() int }
	if err == nil || !errors.As(err, &coded) || coded.Code() != 5 {
		return nil
	}
	return daemonproto.ErrorWithKind("CONFLICT", "ad hoc enrollment is busy; retry dispatch", "adhoc_enrollment_preparation_busy")
}

func classifyRetainedRead(err error) error {
	if busy := classifyRetainedBusy(err); busy != nil {
		return errors.Join(busy, err)
	}
	return err
}

// PrepareExistingIssuerProvenance lets the existing authenticated issuer
// migrate legacy provenance before enrollment classification requires it. The
// candidate read grants no trust: the original opener retains all placement,
// source-fence, locator, witness and key checks before migration.
func PrepareExistingIssuerProvenance(ctx context.Context, cfg Config) (err error) {
	if err = ValidateIssuerPlacement(cfg); err != nil {
		return err
	}
	candidate, err := provenanceMigrationCandidate(ctx, cfg)
	if err != nil {
		return err
	}
	if !candidate {
		return nil
	}
	ctx, finish, err := startEnrollmentActivity(ctx, cfg)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, finish()) }()
	err = WithEnrollmentOwnership(ctx, cfg, func(owned context.Context) (err error) {
		// Reclassify after native admission; an old read cannot authorize migration.
		candidate, err := provenanceMigrationCandidate(owned, cfg)
		if err != nil {
			return err
		}
		if candidate {
			source, openErr := openStore(owned, cfg, false)
			if openErr != nil {
				return openErr
			}
			return source.Close()
		}
		return nil
	})
	return err
}

func provenanceMigrationCandidate(ctx context.Context, cfg Config) (candidate bool, err error) {
	// This actual-use pre-step shares the ordinary opener's existing busy policy.
	// Administrative enrollment and renewal retain their zero-wait readers.
	reader := retainedEnrollmentReader(ctx, cfg.Path)
	var db *sql.DB
	var beginner enrollmentBeginner
	if reader != nil {
		beginner = reader.conn
	} else {
		db, err = sql.Open("sqlite", sqliteuri.File(cfg.Path, "mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(5000)"))
		if err != nil {
			return false, err
		}
		defer func() { err = errors.Join(err, db.Close()) }()
		beginner = db
	}
	classify := func(e error) error {
		if reader != nil {
			return classifyRetainedRead(e)
		}
		return e
	}
	tx, err := beginner.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return false, classify(err)
	}
	defer func() {
		if rollbackErr := tx.Rollback(); rollbackErr != nil && !errors.Is(rollbackErr, sql.ErrTxDone) {
			err = errors.Join(err, rollbackErr)
		}
	}()
	var version, identity string
	if err = tx.QueryRowContext(ctx, `SELECT value FROM _dispatch_admission_meta WHERE key='schema_version'`).Scan(&version); err != nil {
		return false, classify(enrollmentMetadataFailure(err))
	}
	if err = tx.QueryRowContext(ctx, `SELECT value FROM _dispatch_admission_meta WHERE key='authority_id'`).Scan(&identity); err != nil {
		return false, classify(enrollmentMetadataFailure(err))
	}
	present, err := checkedContinuityProvenance(ctx, tx, cfg.Path, identity)
	if err != nil {
		return false, classify(err)
	}
	var tables int
	if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type='table' AND name IN ('adhoc_issuer_epochs','adhoc_continuity','adhoc_issued_references','adhoc_binding_epochs')`).Scan(&tables); err != nil {
		return false, classify(err)
	}
	candidate = !present && tables == 4 && (version == "2" || version == "3") && daemonproto.ValidLifecycleID(identity)
	return candidate, commitReadTx(ctx, tx)
}

// sourceConnectionKey borrows a connection after its SQL transaction committed.
// The filesystem publication takes a fresh reservation on this same connection.
type sourceConnectionKey struct{}

type sourceWriterKey struct{}
type sourceWriter struct {
	db   *sql.DB
	conn *sql.Conn
}

// sourceFilesystemEffect serializes the complete filesystem effect with fence
// installation. It never waits for a continuity lock while holding the writer.
// A borrowed writer is private to an already checked native transition.
func sourceFilesystemEffect(ctx context.Context, db *sql.DB, fn func() error) (err error) {
	if writer, ok := ctx.Value(sourceWriterKey{}).(sourceWriter); ok {
		if writer.db != db || writer.conn == nil {
			return continuityFailure()
		}
		if err := escalation.CheckMaintenanceWriter(ctx, writer.conn); err != nil {
			return err
		}
		return fn()
	}
	if db == nil {
		return continuityFailure()
	}
	if borrowed, ok := ctx.Value(sourceConnectionKey{}).(sourceWriter); ok {
		if borrowed.db != db || borrowed.conn == nil {
			return continuityFailure()
		}
		return withWriterConnection(ctx, borrowed.conn, false, func(*sql.Conn) error { return fn() })
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, closeIssuerWriter(conn)) }()
	return withWriterConnection(ctx, conn, false, func(*sql.Conn) error { return fn() })
}

func withEnrollmentFilesystem(ctx context.Context, cfg Config, fn func() error) (err error) {
	// The issuer-directory effect takes its own source reservation after the
	// receipt is prepared. Native contention here is independently retryable;
	// classify after close so an unrelated cleanup failure cannot be hidden.
	defer func() {
		if err != nil {
			failure := classifyStoreFailure(ctx, err)
			if failure.kind == "transient" && failure.category == "store_busy" {
				err = errors.Join(daemonproto.ErrorWithKind("CONFLICT", "ad hoc enrollment filesystem reservation is busy; retry enrollment", "adhoc_enrollment_filesystem_busy"), err)
			}
		}
	}()
	db, err := openVerifiedIssuerDB(ctx, sqliteuri.File(cfg.Path, "mode=rw&_pragma=busy_timeout(0)"))
	if err != nil {
		return err
	}
	db.SetMaxOpenConns(1)
	defer func() { err = errors.Join(err, db.Close()) }()
	return sourceFilesystemEffect(ctx, db, fn)
}

type sourceFilesystemDBKey struct{}

func validateEnrollmentDirectory(path string, resume ...originEnrollment) error {
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	if _, err := privateDirectory(path); err != nil {
		return err
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.Name() == "continuity.lock" || entry.Name() == "continuity.lock.anchor" {
			continue
		}
		if len(resume) == 1 && (entry.Name() == "witness.json" || entry.Name() == resume[0].Nonce+".key") {
			continue
		}
		return enrollmentRecovery()
	}
	return nil
}

// sourceWitnessRecovery only reconciles an existing witness against the head
// already validated under the continuity lock. It acquires no SQL writer and
// changes no source rows. The maintenance fence is still read before publication.
func sourceWitnessRecovery(ctx context.Context, db *sql.DB, fn func() error) (err error) {
	if db == nil {
		return continuityFailure()
	}
	if _, ok := ctx.Value(sourceWriterKey{}).(sourceWriter); ok {
		return sourceFilesystemEffect(ctx, db, fn)
	}
	var conn *sql.Conn
	if borrowed, ok := ctx.Value(sourceConnectionKey{}).(sourceWriter); ok {
		if borrowed.db != db || borrowed.conn == nil {
			return continuityFailure()
		}
		conn = borrowed.conn
	} else {
		conn, err = db.Conn(ctx)
		if err != nil {
			return err
		}
		defer func() { err = errors.Join(err, closeIssuerWriter(conn)) }()
	}
	if _, err = conn.ExecContext(ctx, "BEGIN"); err != nil {
		return err
	}
	defer func() {
		rollbackIssuerTransaction(ctx, conn, &err)
	}()
	if err = escalation.CheckMaintenanceWriter(ctx, conn); err != nil {
		return err
	}
	return fn()
}

// readEnrollmentResume opens only an existing, query-only source. The returned
// receipt is rechecked inside enrollment classification and the native writer.
func readEnrollmentResume(ctx context.Context, cfg Config) (record *originEnrollment, raw []byte, err error) {
	if reader := retainedEnrollmentReader(ctx, cfg.Path); reader != nil {
		var identity string
		if err = reader.conn.QueryRowContext(ctx, `SELECT value FROM _dispatch_admission_meta WHERE key='authority_id'`).Scan(&identity); err != nil {
			return nil, nil, classifyRetainedRead(err)
		}
		return readIssuerResume(ctx, reader.conn, cfg.Path, identity)
	}
	db, err := sql.Open("sqlite", sqliteuri.File(cfg.Path, "mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(0)"))
	if err != nil {
		return nil, nil, err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	var identity string
	if err = db.QueryRowContext(ctx, `SELECT value FROM _dispatch_admission_meta WHERE key='authority_id'`).Scan(&identity); err != nil {
		return nil, nil, err
	}
	return readIssuerResume(ctx, db, cfg.Path, identity)
}
