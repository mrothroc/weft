package adhoclease

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/daemon/sqliteuri"
)

// IssuerEnrollment is an audience-independent public enrollment snapshot.
type IssuerEnrollment struct {
	IssuerID    string
	IssuerEpoch string
}

type issuerRecoveryStateError struct {
	state string
	cause error
}

func (e *issuerRecoveryStateError) Error() string           { return e.cause.Error() }
func (e *issuerRecoveryStateError) Unwrap() error           { return e.cause }
func (e *issuerRecoveryStateError) EnrollmentState() string { return e.state }

func enrollmentRecovery() error { return enrollmentRecoveryState("inconsistent witness") }

func enrollmentRecoveryState(state string) error {
	return &issuerRecoveryStateError{state: state, cause: daemonproto.ErrorWithKind("CONFLICT", "ad hoc enrollment requires separate recovery", "adhoc_enrollment_recovery_required")}
}

// EnrollmentEligible positively recognizes the supported, drained pre-enrollment
// schema. Missing tables, unfinished enrollment and reader failures never qualify.
func EnrollmentEligible(ctx context.Context, cfg Config) (eligible bool, err error) {
	err = WithEnrollmentReader(ctx, cfg, func(value bool) error {
		eligible = value
		return nil
	})
	return eligible, err
}

// enrollmentBeginner is the shared read surface of a *sql.DB and a *sql.Conn.
type enrollmentBeginner interface {
	BeginTx(ctx context.Context, opts *sql.TxOptions) (*sql.Tx, error)
}

// enrollmentCommitProbe is nil in production. Tests set it to end the read-only
// transaction's context at the seam between the last classification query and
// Commit, reproducing the driver's background rollback without timing.
var enrollmentCommitProbe func(*sql.Tx)

// commitReadTx commits a completed read-only transaction. database/sql rolls a
// transaction back in the background when its context ends, and the next Commit
// returns sql.ErrTxDone, which does not wrap the context error. commitReadError
// restores the caller's captured cancellation cause in that case.
func commitReadTx(ctx context.Context, tx *sql.Tx) error {
	if enrollmentCommitProbe != nil {
		enrollmentCommitProbe(tx)
	}
	return commitReadError(ctx, tx.Commit())
}

// commitReadError returns a read transaction's commit result unchanged unless
// the context has ended and the driver already rolled the transaction back. A
// real commit failure under a live context is never relabelled a cancellation.
func commitReadError(ctx context.Context, err error) error {
	if err == nil || !errors.Is(err, sql.ErrTxDone) {
		return err
	}
	cause := context.Cause(ctx)
	if cause == nil {
		return err
	}
	return errors.Join(cause, err)
}

// WithEnrollmentReader keeps the classified read-only connection attached during
// bootstrap. Competing readers cannot reconstruct its WAL index during cutover.
// An actual-use retained connection (RetainEnrollmentReader) is borrowed for the
// whole bootstrap span; administrative callers keep the zero-wait fallback.
func WithEnrollmentReader(ctx context.Context, cfg Config, fn func(bool) error) (err error) {
	_, err = WithEnrollmentReaderStatus(ctx, cfg, fn)
	return err
}

func directEnrollmentBusy(err error) bool {
	switch err.(type) {
	case interface{ Unwrap() error }, interface{ Unwrap() []error }:
		return false
	}
	coded, ok := err.(interface{ Code() int })
	return ok && (coded.Code() == 5 || coded.Code() == 261)
}

// WithEnrollmentReaderStatus reports only direct contention on the first
// unowned eligibility read with a clean close. A pending recheck or callback
// cannot confer that status on its caller.
func WithEnrollmentReaderStatus(ctx context.Context, cfg Config, fn func(bool) error) (initialBusy bool, err error) {
	if !filepath.IsAbs(cfg.Path) {
		return false, enrollmentRecovery()
	}
	retained := retainedEnrollmentReader(ctx, cfg.Path)
	var db *sql.DB
	var reader enrollmentBeginner
	if retained != nil {
		reader = retained.conn
	} else {
		db, err = sql.Open("sqlite", sqliteuri.File(cfg.Path, "mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(0)"))
		if err != nil {
			return false, err
		}
		db.SetMaxOpenConns(1)
		db.SetMaxIdleConns(1)
		defer func() {
			closeErr := db.Close()
			initialBusy = initialBusy && closeErr == nil
			err = errors.Join(err, closeErr)
		}()
		reader = db
	}
	closeOwned := func() error {
		if db == nil {
			return nil
		}
		return db.Close()
	}
	classify := func(e error) error {
		if retained != nil {
			return classifyRetainedRead(e)
		}
		return e
	}
	eligible, err := enrollmentEligible(ctx, cfg, reader)
	if retained == nil && enrollmentOwner(ctx, cfg) == nil && directEnrollmentBusy(err) {
		return true, err
	}
	err = classify(err)
	var pending *issuerRecoveryStateError
	if errors.As(err, &pending) && pending.state == "ENROLLING" && enrollmentOwner(ctx, cfg) == nil {
		original := err
		owner, acquisitionErr := acquireEnrollmentOwner(ctx, cfg)
		if acquisitionErr != nil {
			err = acquisitionErr
			return false, errors.Join(original, err)
		}
		eligible, err = enrollmentEligible(owner.context, cfg, reader)
		err = errors.Join(classify(err), closeOwned())
		owner.close()
		if err == nil && eligible {
			return false, enrollmentRecovery()
		}
	}
	if err != nil {
		return false, err
	}
	// Release the observation lock before the caller performs its own work.
	return false, fn(eligible)
}

func enrollmentEligible(ctx context.Context, cfg Config, reader enrollmentBeginner) (eligible bool, err error) {
	tx, err := reader.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	eligible, err = enrollmentEligibleQuery(ctx, cfg, tx)
	if err != nil {
		return false, err
	}
	return eligible, commitReadTx(ctx, tx)
}

func enrollmentEligibleQuery(ctx context.Context, cfg Config, q originReader) (bool, error) {
	var err error
	var version, identity string
	if err = q.QueryRowContext(ctx, `SELECT value FROM _dispatch_admission_meta WHERE key='schema_version'`).Scan(&version); err != nil {
		return false, enrollmentMetadataFailure(err)
	}
	if err = q.QueryRowContext(ctx, `SELECT value FROM _dispatch_admission_meta WHERE key='authority_id'`).Scan(&identity); err != nil || !daemonproto.ValidLifecycleID(identity) {
		return false, enrollmentMetadataFailure(err)
	}
	if cfg.checkEnrollmentRoot {
		// Match the physical parent recorded by openStore even when a
		// caller supplied a symlinked ancestor. Never resolve journal text.
		parent, err := canonicalPlacementPath(filepath.Dir(cfg.IssuerDirectory))
		if err != nil {
			return false, placementConflict()
		}
		if err = checkAuthorityRoot(ctx, q, parent, false); err != nil {
			return false, err
		}
	}
	present, err := checkedContinuityProvenance(ctx, q, cfg.Path, identity)
	if err != nil {
		return false, err
	}
	var tables int
	if err = q.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type='table' AND name IN ('adhoc_issuer_epochs','adhoc_continuity','adhoc_issued_references','adhoc_binding_epochs')`).Scan(&tables); err != nil {
		return false, err
	}
	if tables != 0 {
		if tables != 4 || (version != "2" && version != "3") || !present {
			return false, enrollmentRecovery()
		}
		return false, nil
	}
	// Completed enrollment is observation only. Genesis and pending cutover
	// still require the source fence before any preparation or filesystem effect.
	if err = escalation.CheckMaintenanceWriter(ctx, q); err != nil {
		return false, err
	}
	var pending int
	if err = q.QueryRowContext(ctx, `SELECT count(*) FROM _dispatch_admission_meta WHERE key='adhoc_enrollment'`).Scan(&pending); err != nil {
		return false, err
	}
	if pending != 0 {
		if p := preparedEnrollment(ctx, cfg); p != nil {
			var original []byte
			if err = q.QueryRowContext(ctx, `SELECT value FROM _dispatch_admission_meta WHERE key='adhoc_enrollment'`).Scan(&original); err != nil || string(original) != string(p.original) {
				return false, enrollmentRecovery()
			}
			pending = 0
		}
	}
	if version != "2" || pending != 0 {
		if version == "2" && pending != 0 {
			return false, enrollmentRecoveryState(pendingEnrollmentState(ctx, q, cfg.Path, identity))
		}
		return false, enrollmentRecovery()
	}
	if err = requireLegacyDrain(ctx, q); err != nil {
		return false, err
	}
	return true, nil
}

// ReadExistingEnrollment verifies a completed enrollment under source ownership.
// Neither a newly eligible journal nor missing continuity permits creation.
func ReadExistingEnrollment(ctx context.Context, cfg Config) (out IssuerEnrollment, err error) {
	if err = CheckEnrollmentOwnership(ctx, cfg.Path); err != nil {
		return out, err
	}
	if err = ValidateIssuerPlacement(cfg); err != nil {
		return out, err
	}
	_, err = withContinuityValidation(ctx, continuityRequest{mode: continuityEstablish, directory: cfg.IssuerDirectory, existing: true, sourcePath: cfg.Path, action: func(scoped context.Context, _ continuityHead) error {
		var e error
		out, e = enrollIssuerScoped(scoped, cfg, false, false)
		return e
	}})
	if failure, ok := err.(*continuityValidationError); ok && failure.acquisition && errors.Is(err, os.ErrNotExist) {
		return out, enrollmentRecovery()
	}
	return out, err
}

// EnrollIssuer selects writes only after locked, read-only classification. The
// caller creates the independently validated parent only for eligible genesis.
func EnrollIssuer(ctx context.Context, cfg Config, rotate bool) (out IssuerEnrollment, err error) {
	cfg = cfg.ForEnrollment()
	if err = ValidateIssuerPlacement(cfg); err != nil {
		return out, err
	}
	eligible, e := EnrollmentEligible(ctx, cfg)
	if e != nil {
		return out, e
	}
	if eligible && preparedEnrollment(ctx, cfg) == nil {
		if _, e := os.Lstat(cfg.IssuerDirectory); e == nil {
			return out, enrollmentRecovery()
		} else if !errors.Is(e, os.ErrNotExist) {
			return out, e
		}
		if rotate {
			return out, daemonproto.ErrorWithKind("NOT_FOUND", "no enrolled ad hoc issuer", "adhoc_enrollment_missing")
		}
	}

	err = WithEnrollmentPreparation(ctx, cfg, nil, func(scoped context.Context) error {
		var e error
		out, e = enrollIssuerPrepared(scoped, cfg, rotate)
		return e
	})
	return out, err
}

func enrollIssuerPrepared(ctx context.Context, cfg Config, rotate bool) (out IssuerEnrollment, err error) {
	if err = ValidateIssuerPlacement(cfg); err != nil {
		return out, err
	}
	eligible, err := EnrollmentEligible(ctx, cfg)
	if err != nil {
		return out, err
	}
	if eligible && rotate {
		if _, e := os.Lstat(cfg.IssuerDirectory); errors.Is(e, os.ErrNotExist) {
			return out, daemonproto.ErrorWithKind("NOT_FOUND", "no enrolled ad hoc issuer", "adhoc_enrollment_missing")
		} else if e != nil {
			return out, e
		}
		return out, enrollmentRecovery()
	}
	created := false
	if eligible {
		err = withEnrollmentFilesystem(ctx, cfg, func() error {
			if _, e := os.Lstat(cfg.IssuerDirectory); errors.Is(e, os.ErrNotExist) {
				if e = os.Mkdir(cfg.IssuerDirectory, 0700); e == nil {
					created = true
					parent, e := os.Open(filepath.Dir(cfg.IssuerDirectory))
					if e != nil {
						return e
					}
					if e = errors.Join(parent.Sync(), parent.Close()); e != nil {
						return e
					}
				} else if !errors.Is(e, os.ErrExist) {
					return e
				}
			} else if e != nil {
				return e
			}
			if _, err = privateDirectory(cfg.IssuerDirectory); err != nil {
				return err
			}
			return nil
		})
	}
	if err != nil {
		return out, err
	}
	_, err = withContinuityValidation(ctx, continuityRequest{mode: continuityEstablish, directory: cfg.IssuerDirectory, existing: !created, sourcePath: cfg.Path, action: func(ctx context.Context, _ continuityHead) error {
		var e error
		out, e = enrollIssuerScoped(ctx, cfg, rotate, created)
		return e
	}})
	if failure, ok := err.(*continuityValidationError); ok && failure.acquisition {
		var recovery *authorityRecoveryError
		if errors.Is(err, os.ErrNotExist) || (eligible && errors.As(err, &recovery)) {
			return out, enrollmentRecovery()
		}
	}
	return out, err
}

func enrollIssuerScoped(ctx context.Context, cfg Config, rotate, created bool) (out IssuerEnrollment, err error) {
	eligible, err := EnrollmentEligible(ctx, cfg)
	if err != nil {
		return out, err
	}
	if !eligible {
		reader, e := OpenExistingIssuer(ctx, cfg)
		if e != nil {
			return out, e
		}
		var head continuityHead
		out, head, e = reader.enrollmentProofHeld(ctx)
		cfg.verified = &issuerEnrollmentProof{continuity: reader.store.continuity, head: head}
		e = errors.Join(e, reader.Close())
		if e != nil {
			return out, e
		}
		if !rotate {
			return out, nil
		}
	} else {
		if !created {
			return out, enrollmentRecovery()
		}
		entries, e := os.ReadDir(cfg.IssuerDirectory)
		if e != nil {
			return out, e
		}
		for _, entry := range entries {
			if entry.Name() != "continuity.lock" && entry.Name() != "continuity.lock.anchor" {
				return out, enrollmentRecovery()
			}
		}
	}
	// The native lock spans classification, writable handoff and result capture.
	s, err := openStore(ctx, cfg, true)
	if err != nil {
		return out, err
	}
	defer func() { err = errors.Join(err, s.Close()) }()
	if rotate {
		if err = s.RotateReferenceIssuer(ctx); err != nil {
			return out, err
		}
	}
	return (&ExistingIssuer{store: s}).enrollmentHeld(ctx)
}

func (r *ExistingIssuer) enrollmentHeld(ctx context.Context) (IssuerEnrollment, error) {
	out, _, err := r.enrollmentProofHeld(ctx)
	return out, err
}

func (r *ExistingIssuer) enrollmentProofHeld(ctx context.Context) (out IssuerEnrollment, head continuityHead, err error) {
	b, head, err := r.issuerSnapshotHeld(ctx, "bootstrap", "", true)
	if err != nil {
		return out, head, err
	}
	for _, key := range b.Keys {
		if key.HistoryOnly {
			return out, head, enrollmentRecovery()
		}
		out = IssuerEnrollment{IssuerID: key.IssuerID, IssuerEpoch: key.IssuerEpoch}
	}
	if out.IssuerEpoch == "" {
		return out, head, enrollmentRecovery()
	}
	return out, head, nil
}

// ValidateIssuerPlacement is shared by administrative and actual-use composition.
// It compares physical paths on both sides: the issuer resolver canonicalizes
// its root, so the source and runtime roots must be canonicalized the same way
// or an overlap behind a symlinked ancestor is missed.
func ValidateIssuerPlacement(cfg Config) error {
	project := filepath.Dir(cfg.Path)
	if filepath.Base(project) == ".weft" {
		project = filepath.Dir(project)
	}
	physicalProject, err := canonicalPlacementPath(project)
	if err != nil {
		return placementConflict()
	}
	physicalRuntime, err := canonicalPlacementPath(cfg.Layout.Root)
	if err != nil {
		return placementConflict()
	}
	physicalIssuer, err := canonicalPlacementPath(cfg.IssuerDirectory)
	if err != nil {
		return placementConflict()
	}
	if !outsideDirectory(physicalProject, physicalIssuer) || !outsideDirectory(physicalRuntime, physicalIssuer) {
		return placementConflict()
	}
	return nil
}

func placementConflict() error {
	return daemonproto.ErrorWithKind("CONFLICT", "configure WEFT_ADHOC_AUTHORITY_ROOT outside source and runtime", "adhoc_reference_bootstrap_required")
}

type issuerEnrollmentProof struct {
	continuity *Continuity
	head       continuityHead
}

func enrollmentMetadataFailure(err error) error {
	if err == nil || errors.Is(err, sql.ErrNoRows) {
		return enrollmentRecovery()
	}
	var coded interface{ Code() int }
	// SQLITE_ERROR on these fixed queries indicates inconsistent metadata schema.
	if errors.As(err, &coded) && coded.Code()&0xff == 1 {
		return enrollmentRecovery()
	}
	return err
}

func pendingEnrollmentState(ctx context.Context, q rowReader, path, identity string) string {
	var raw []byte
	if err := q.QueryRowContext(ctx, `SELECT value FROM _dispatch_admission_meta WHERE key='adhoc_enrollment'`).Scan(&raw); err != nil {
		return "inconsistent witness"
	}
	digest, err := AttachmentDigest(path, identity)
	if err != nil {
		return "inconsistent witness"
	}
	if _, err = validateOriginResume(raw, digest, identity); err != nil {
		return "inconsistent witness"
	}
	return "ENROLLING"
}
