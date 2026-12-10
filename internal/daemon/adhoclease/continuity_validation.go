package adhoclease

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"
	"wefthq.dev/weft/internal/daemon/sqliteuri"
)

type continuityMode uint8

const (
	continuityRecover continuityMode = iota
	continuityEstablish
	continuityEnrollmentRead
	continuityCommitted
	continuityInspect
	continuityBinding
	continuityProvenance
	continuityHeadRead
	continuityRecordRead
	continuityRecordWrite
	continuityRecordRecovery
	continuityIssuerRead
	continuityWrite
	continuityRenew
)

// Only withContinuityValidation creates production proofs. A proof is confined
// to its callback, directory and owner; establishment may hand its provisional
// scope to the store being constructed, never to an already-live peer store.
type continuityScopeProof struct {
	directory   string
	owner       *Store
	provisional bool
	active      atomic.Bool
	mu          sync.Mutex
	borrowers   int
	joined      chan struct{}
}
type continuityScopeKey struct{}

type continuityRequest struct {
	mode             continuityMode
	store            *Store
	witness          *Continuity
	directory        string
	sourcePath       string
	existing         bool
	inspectionWait   time.Duration
	inspectionAbsent bool
	reader           rowReader
	path, issuer     string
	record           continuityRecord
	kind             string
	mutate           func(*sql.Conn) error
	action           func(context.Context, continuityHead) error
}
type continuityResult struct {
	head     continuityHead
	record   continuityRecord
	present  bool
	identity string
}
type continuityValidationError struct {
	err         error
	acquisition bool
}

func (e *continuityValidationError) Error() string { return e.err.Error() }
func (e *continuityValidationError) Unwrap() error { return e.err }

func renewalAdmission(s *Store) chan struct{} {
	s.validationOnce.Do(func() { s.validationAdmission = make(chan struct{}, 1); s.validationAdmission <- struct{}{} })
	return s.validationAdmission
}

// withContinuityValidation is the sole acquisition/validation/publication owner.
// Callback failures are operation failures, not validation evidence. All nested
// validation re-enters this boundary with the callback's scoped context.
func withContinuityValidation(ctx context.Context, r continuityRequest) (out continuityResult, err error) {
	w := r.witness
	s := r.store
	if s == nil && w != nil {
		s = w.owner
	}
	directory := r.directory
	if w != nil {
		directory = w.directory
	}
	if directory == "" && s != nil {
		directory = s.issuerDirectory
	}
	proof, _ := ctx.Value(continuityScopeKey{}).(*continuityScopeProof)
	// A borrower retains the native lifetime, not just a sampled active flag.
	// The root marks closing before joining borrowers and releasing flock.
	if proof != nil {
		proof.mu.Lock()
		borrowed := proof.active.Load()
		if borrowed {
			proof.borrowers++
		}
		proof.mu.Unlock()
		if borrowed {
			defer func() {
				proof.mu.Lock()
				proof.borrowers--
				if !proof.active.Load() && proof.borrowers == 0 && proof.joined != nil {
					close(proof.joined)
				}
				proof.mu.Unlock()
			}()
		}
	}
	if directory == "" && proof != nil {
		directory = proof.directory
	}
	if s == nil && proof != nil {
		s = proof.owner
	}
	if w != nil && w.owner == nil && (r.mode == continuityEstablish || r.mode == continuityBinding) {
		if s != nil && s.db != nil {
			w.owner = s
		}
	}
	// Failure publication cannot be skipped by caller cancellation. It joins only
	// an already-admitted UPDATE; it never holds admission while waiting for flock.
	acquiring := false
	publish := func(cause error) error {
		cause = captureStoreFailure(ctx, cause)
		class := classifyStoreFailure(ctx, cause)
		if acquiring && r.mode == continuityInspect && class.kind != "transient" {
			// Retain the inspection surface's hard-acquisition refusal kind,
			// while preserving the actual cause for classification/readback.
			cause = errors.Join(issuerContextRecovery(), cause)
		}
		if s != nil {
			gate := renewalAdmission(s)
			<-gate
			changed := false
			if class.kind == "transient" && !s.quarantined.Load() {
				s.validationEpoch++
				s.validationCause = cause
				changed = !s.continuityUnresolved.Load()
				s.continuityUnresolved.Store(true)
			} else if class.kind != "transient" {
				changed = !s.quarantined.Load()
				s.quarantined.Store(true)
			}
			gate <- struct{}{}
			if changed {
				slog.Warn("ad hoc continuity validation failed", "classification", class.kind, "category", class.category, "error", cause)
			}
		}
		return &continuityValidationError{err: cause, acquisition: acquiring}
	}
	if proof != nil && directory != "" {
		directory, err = filepath.EvalSymlinks(directory)
		if err != nil {
			return out, publish(err)
		}
	}
	if proof != nil && (!proof.active.Load() || proof.directory != directory || (s != nil && proof.owner != nil && proof.owner != s && !proof.provisional)) {
		return out, publish(continuityFailure())
	}
	// Observation-only modes cannot turn a metadata result into effect admission.
	switch r.mode {
	case continuityBinding, continuityProvenance, continuityHeadRead, continuityRecordRead, continuityRecordWrite, continuityRecordRecovery, continuityIssuerRead:
		if r.action != nil || r.mutate != nil {
			return out, publish(continuityFailure())
		}
	case continuityEnrollmentRead:
		if !r.existing || r.action == nil || r.mutate != nil || s != nil || w != nil {
			return out, publish(continuityFailure())
		}
	case continuityEstablish:
		if s != nil && s.continuity != nil {
			return out, publish(continuityFailure())
		}
	}
	requiresWitness := r.mode == continuityRecover || r.mode == continuityCommitted || r.mode == continuityInspect || r.mode == continuityBinding || r.mode == continuityRecordRead || (r.mode == continuityRecordWrite || r.mode == continuityRecordRecovery) || r.mode == continuityWrite || r.mode == continuityRenew
	if r.inspectionAbsent && (r.mode != continuityInspect || !r.existing || r.inspectionWait <= 0) {
		return out, publish(continuityFailure())
	}
	if requiresWitness && w == nil && !r.inspectionAbsent {
		return out, publish(continuityFailure())
	}
	switch r.mode {
	case continuityCommitted, continuityProvenance, continuityHeadRead, continuityIssuerRead:
		if r.reader == nil {
			return out, publish(continuityFailure())
		}
	case continuityWrite:
		if r.mutate == nil {
			return out, publish(continuityFailure())
		}
	}
	var epoch uint64
	if r.mode == continuityRenew {
		if s == nil || w == nil || r.action == nil {
			return out, publish(continuityFailure())
		}
		gate := renewalAdmission(s)
		select {
		case <-ctx.Done():
			return out, captureStoreFailure(ctx, ctx.Err())
		case <-gate:
		}
		if s.quarantined.Load() {
			gate <- struct{}{}
			return out, &continuityValidationError{err: continuityFailure()}
		}
		if !s.continuityUnresolved.Load() {
			defer func() { gate <- struct{}{} }()
			if err := ctx.Err(); err != nil {
				return out, captureStoreFailure(ctx, err)
			}
			return out, r.action(ctx, continuityHead{})
		}
		epoch = s.validationEpoch
		gate <- struct{}{}
	}
	needsLock := r.mode == continuityEnrollmentRead || r.mode == continuityRecover || r.mode == continuityEstablish || r.mode == continuityCommitted || r.mode == continuityInspect || r.mode == continuityWrite || r.mode == continuityRenew || r.mode == continuityRecordRead || (r.mode == continuityRecordWrite || r.mode == continuityRecordRecovery)
	if needsLock && s != nil && s.quarantined.Load() {
		return out, &continuityValidationError{err: continuityFailure()}
	}
	if needsLock && proof == nil && !r.inspectionAbsent {
		acquiring = true
		directory, err = filepath.EvalSymlinks(directory)
		if err != nil {
			return out, publish(err)
		}
		var release func()

		var sourceDB *sql.DB
		if w != nil {
			sourceDB = w.db
		} else if s != nil {
			sourceDB = s.db
		}
		if !r.existing && sourceDB == nil {
			if r.sourcePath == "" {
				return out, publish(continuityFailure())
			}
			sourceDB, err = openVerifiedIssuerDB(ctx, sqliteuri.File(r.sourcePath, "mode=rw&_pragma=busy_timeout(0)"))
			if err != nil {
				return out, publish(err)
			}
			sourceDB.SetMaxOpenConns(1)
			defer func() { err = errors.Join(err, sourceDB.Close()) }()
		}
		lockContext := context.WithValue(ctx, sourceFilesystemDBKey{}, sourceDB)
		cancelLock := func() {}
		if r.mode == continuityInspect && r.inspectionWait > 0 {
			lockContext, cancelLock = context.WithTimeout(ctx, r.inspectionWait)
		}
		if r.existing {
			release, err = lockExistingContinuity(lockContext, directory)
		} else {
			release, err = lockContinuity(lockContext, directory)
		}
		cancelLock()
		if err != nil {
			return out, publish(err)
		}
		acquiring = false
		owner := s
		if owner == nil {
			owner = &Store{}
		}
		proof = &continuityScopeProof{directory: directory, owner: owner, provisional: r.mode == continuityEstablish, joined: make(chan struct{})}
		proof.active.Store(true)
		defer func() {
			proof.mu.Lock()
			proof.active.Store(false)
			if proof.borrowers == 0 {
				close(proof.joined)
			}
			proof.mu.Unlock()
			<-proof.joined
			release()
		}()
		ctx = context.WithValue(ctx, continuityScopeKey{}, proof)
		if s == nil {
			s = owner
		}
		if r.mode == continuityEstablish && w != nil && w.owner == nil && owner.db != nil {
			w.owner = owner
		}
	}
	if needsLock && s != nil && s.quarantined.Load() {
		return out, &continuityValidationError{err: continuityFailure()}
	}
	switch r.mode {
	case continuityRecover, continuityWrite, continuityRenew:
		if w == nil {
			return out, publish(continuityFailure())
		}
		out.head, err = w.recover(ctx)
	case continuityCommitted:
		out.head, err = verifyCommittedIssuer(ctx, r.reader, w)
	case continuityInspect:
		if r.inspectionAbsent {
			_, err = os.Lstat(directory)
			if !errors.Is(err, os.ErrNotExist) {
				return out, publish(continuityFailure())
			}
			err = nil
		} else {
			err = w.checkIdentity()
		}
	case continuityBinding:
		err = w.checkIdentity()
	case continuityProvenance:
		out.present, err = verifyAttachmentProvenance(ctx, r.reader, r.path, r.issuer)
	case continuityHeadRead:
		out.head, err = readContinuityHead(ctx, r.reader)
	case continuityRecordRead:
		out.record, err = w.load()
	case continuityRecordRecovery:
		err = sourceWitnessRecovery(ctx, w.db, func() error { return w.save(r.record) })
	case continuityRecordWrite:
		err = sourceFilesystemEffect(ctx, w.db, func() error { return w.save(r.record) })
	case continuityIssuerRead:
		err = r.reader.QueryRowContext(ctx, `SELECT value FROM _dispatch_admission_meta WHERE key='authority_id'`).Scan(&out.identity)
		if err != nil {
			err = captureStoreFailure(ctx, err)
			if classifyStoreFailure(ctx, err).kind != "transient" {
				err = errors.Join(issuerContextRecovery(), err)
			}
		}
	case continuityEnrollmentRead:
		// Only wait on the existing native lock and re-read enrollment metadata.
		// No witness recovery, publication or provisional creator scope is granted.
	case continuityEstablish:
		// Establishment validates partial/genesis state through nested fixed
		// modes; it cannot supply a checked live renewal grant of its own.
	default:
		err = continuityFailure()
	}
	// An establishing caller must distinguish absent genesis material before it
	// can create it. No usable Store exists on this provisional read failure.
	if err != nil && r.mode == continuityRecordRead && proof != nil && proof.provisional {
		return out, err
	}
	if err != nil {
		return out, publish(err)
	}
	if r.mode == continuityWrite {
		return out, w.writeTransition(ctx, out.head, r.kind, r.mutate)
	}
	if r.mode == continuityRenew {
		gate := renewalAdmission(s)
		select {
		case <-ctx.Done():
			return out, captureStoreFailure(ctx, ctx.Err())
		case <-gate:
		}
		defer func() { gate <- struct{}{} }()
		if s.quarantined.Load() {
			return out, &continuityValidationError{err: continuityFailure()}
		}
		if s.validationEpoch != epoch {
			return out, &continuityValidationError{err: s.validationCause}
		}
		if err := ctx.Err(); err != nil {
			return out, captureStoreFailure(ctx, err)
		}
		if err = r.action(ctx, out.head); err == nil {
			s.continuityUnresolved.Store(false)
			s.validationCause = nil
		}
		return out, err
	}
	if r.action != nil {
		err = r.action(ctx, out.head)
	}
	return out, err
}

func checkedContinuity(ctx context.Context, w *Continuity) error {
	_, err := withContinuityValidation(ctx, continuityRequest{mode: continuityRecover, witness: w})
	return err
}
func checkedContinuityIdentity(ctx context.Context, w *Continuity) error {
	_, err := withContinuityValidation(ctx, continuityRequest{mode: continuityBinding, witness: w})
	return err
}
func checkedContinuityProvenance(ctx context.Context, q rowReader, path, issuer string) (bool, error) {
	out, err := withContinuityValidation(ctx, continuityRequest{mode: continuityProvenance, reader: q, path: path, issuer: issuer})
	return out.present, err
}
func checkedCommittedIssuer(ctx context.Context, q rowReader, w *Continuity) (continuityHead, error) {
	out, err := withContinuityValidation(ctx, continuityRequest{mode: continuityCommitted, witness: w, reader: q, existing: true})
	return out.head, err
}
func checkedContinuityRecord(ctx context.Context, w *Continuity) (continuityRecord, error) {
	out, err := withContinuityValidation(ctx, continuityRequest{mode: continuityRecordRead, witness: w})
	return out.record, err
}
func persistContinuityRecord(ctx context.Context, w *Continuity, record continuityRecord) error {
	_, err := withContinuityValidation(ctx, continuityRequest{mode: continuityRecordWrite, witness: w, record: record})
	return err
}
func persistRecoveredContinuityRecord(ctx context.Context, w *Continuity, record continuityRecord) error {
	_, err := withContinuityValidation(ctx, continuityRequest{mode: continuityRecordRecovery, witness: w, record: record})
	return err
}
func borrowedContinuityContext(ctx context.Context, s *Store) context.Context {
	if s.administrativeScope == nil {
		return ctx
	}
	return context.WithValue(ctx, continuityScopeKey{}, s.administrativeScope)
}

// Keep operation-policy errors out of publication even when they share a Go
// type with an integrity failure. Only the boundary's marked failures publish.
func isContinuityValidationError(err error) bool {
	_, ok := err.(*continuityValidationError)
	return ok
}
