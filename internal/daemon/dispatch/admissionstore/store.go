package admissionstore

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/placement"
)

var (
	// ErrAdmissionRetirementMismatch means a compensated candidate no longer owns its recorded binding.
	ErrAdmissionRetirementMismatch = errors.New("admission retirement binding mismatch")
	// ErrNotFound means no identity has been committed for the scoped key.
	ErrNotFound = errors.New("admission identity not found")
	// ErrConflict refuses changed input at an existing admission key.
	ErrConflict = errors.New("admission key conflicts with recorded input")
	// ErrRetiredSession refuses reuse of an acknowledged abandoned session.
	ErrRetiredSession = errors.New("admission session has been retired")
	// ErrSessionAlreadyBound refuses a second admission owner for a session.
	ErrSessionAlreadyBound = errors.New("admission session is already bound")
)

// SessionBindingError identifies existing ownership without admitting the requested key.
type SessionBindingError struct {
	Key, SessionRef, BoundKey, BoundRunID string
}

func (e *SessionBindingError) Error() string {
	return fmt.Sprintf("admission %q refused: session %q belongs to existing admission %q/run %q: %v", e.Key, e.SessionRef, e.BoundKey, e.BoundRunID, ErrSessionAlreadyBound)
}
func (e *SessionBindingError) Unwrap() error { return ErrSessionAlreadyBound }

func retiredSessionKey(id string) string {
	return fmt.Sprintf("retired_session:v1:%x", sha256.Sum256([]byte(id)))
}
func checkSession(ctx context.Context, conn *sql.Conn, key, session, ownRun string) error {
	if session == "" {
		return nil
	}
	var retired int
	if err := conn.QueryRowContext(ctx, "SELECT count(*) FROM _dispatch_admission_meta WHERE key=?", retiredSessionKey(session)).Scan(&retired); err != nil {
		return err
	}
	var fences int
	if err := conn.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master WHERE type='table' AND name='dispatch_admission_session_fences'").Scan(&fences); err != nil {
		return err
	}
	if fences != 0 {
		var count int
		if err := conn.QueryRowContext(ctx, "SELECT count(*) FROM dispatch_admission_session_fences WHERE session_hash=?", sessionHash(session)).Scan(&count); err != nil {
			return err
		}
		retired += count
	}
	if retired != 0 {
		return fmt.Errorf("session %q: %w", session, ErrRetiredSession)
	}
	var boundKey, boundRun string
	err := conn.QueryRowContext(ctx, "SELECT operation_key,run_id FROM dispatch_admissions WHERE session_ref=? AND run_id<>? LIMIT 1", session, ownRun).Scan(&boundKey, &boundRun)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return &SessionBindingError{Key: key, SessionRef: session, BoundKey: boundKey, BoundRunID: boundRun}
}

// Store is a lazy path-bound journal. Connections are owned by each operation;
// construction and absent-file lookup create no database or directories.
type Store struct {
	path string
	// afterRecoveryRead is a barrier seam for testing replacement before lock
	// acquisition. It runs with all snapshot connections closed; nil in production.
	afterRecoveryRead func()
	// Test barriers for the creator's last close and the observer's handoff.
	beforeEnrollmentClose func(*sql.DB)
	beforeEnrollmentProbe func()
	// busyTimeout overrides the SQLite busy wait for a test that holds the
	// journal lock deliberately. Zero keeps defaultJournalBusyTimeoutMillis.
	busyTimeout time.Duration
}

// New binds an absolute daemon.db path without opening it.
func New(path string) *Store { return &Store{path: path} }

// NewWithBusyTimeoutForTest binds an absolute daemon.db path with a shortened
// SQLite busy wait. It exists only so tests in OTHER packages can hold the
// journal lock deliberately and observe contention without waiting out the
// production five seconds; it must never be called from production code.
// Non-test callers are refused by TestNewWithBusyTimeoutForTestProductionGuard.
func NewWithBusyTimeoutForTest(path string, busyTimeout time.Duration) *Store {
	store := New(path)
	store.busyTimeout = busyTimeout
	return store
}

// busyTimeoutMillis projects the effective busy wait for the SQLite DSN.
func (s *Store) busyTimeoutMillis() int {
	if s.busyTimeout <= 0 {
		return defaultJournalBusyTimeoutMillis
	}
	ms := int(s.busyTimeout / time.Millisecond)
	if ms < 1 {
		return 1
	}
	return ms
}

// Initialize establishes only the existing journal schema/issuer identity for
// trusted provider bootstrap. It allocates no run, attempt, grant or admission.
func (s *Store) Initialize(ctx context.Context) error {
	return s.immediate(ctx, func(conn *sql.Conn) error { return initialize(ctx, conn, s.path) })
}

// Candidate contains validated preparation facts; minting remains Service-owned.
type Candidate struct {
	Scope, Key, Kind, Digest string
	Placement                string
	PredecessorRunID         string
	RetiringRun              string
	FrozenRequest            []byte
	SessionRef               string
}

// Record is committed identity data, never a submission or recovery permit.
type Record struct {
	// ObservedRecoveryGeneration fences prepared handles; it is never persisted as identity.
	ObservedRecoveryGeneration int64 `json:"-"`
	Scope, Key, Kind, Digest   string
	ProviderAdmissionKey       string
	Run                        executor.RunAdmission
	FrozenRequest              []byte
	SessionRef                 string
}

func validateKey(scope, kind, key, digest string) error {
	const maxKeyBytes = 256
	if len(key) > maxKeyBytes {
		return fmt.Errorf("admission_key exceeds %d bytes; supply a shorter producer key", maxKeyBytes)
	}
	if strings.TrimSpace(scope) == "" || (kind != "enqueue" && kind != "redispatch" && kind != "scheduler") || strings.TrimSpace(key) == "" || digest == "" {
		return errors.New("admission requires scope, operation kind, bounded nonblank key and input digest")
	}
	return nil
}

// Lookup checks an existing identity without minting or initializing a store.
// A changed digest refuses before preparation effects.
func (s *Store) Lookup(ctx context.Context, scope, kind, key, digest string) (record Record, err error) {
	if err := validateKey(scope, kind, key, digest); err != nil {
		return Record{}, err
	}
	db, err := s.open(ctx, false)
	if err != nil {
		return Record{}, err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	var exists int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='dispatch_admissions'`).Scan(&exists); err != nil {
		return Record{}, err
	}
	if exists == 0 {
		return Record{}, ErrNotFound
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		return Record{}, err
	}
	defer func() { err = errors.Join(err, conn.Close()) }()
	authority, err := readAuthority(ctx, conn)
	if err != nil {
		return Record{}, err
	}
	return readRecord(ctx, conn, scopedAuthority(authority, scope, kind), key, digest)
}

// Resolve serializes lookup and mint under a pinned BEGIN IMMEDIATE transaction.
// Only the missing-key winner invokes mint. A failed commit submits nothing.
func (s *Store) Resolve(ctx context.Context, c Candidate, mint func() string) (Record, bool, error) {
	return s.resolve(ctx, c, "", "", mint)
}

func (s *Store) resolve(ctx context.Context, c Candidate, preparationID, escalationID string, mint func() string) (Record, bool, error) {
	if err := validateKey(c.Scope, c.Kind, c.Key, c.Digest); err != nil {
		return Record{}, false, err
	}
	if mint == nil || len(c.FrozenRequest) == 0 || !json.Valid(c.FrozenRequest) {
		return Record{}, false, errors.New("admission requires a mint owner and valid frozen request")
	}
	normalized, err := placement.Normalize(c.Placement)
	if err != nil {
		return Record{}, false, err
	}
	if c.Kind == "scheduler" && (preparationID == "" || normalized != "pool") {
		return Record{}, false, ErrSchedulerCapacityFence
	}
	var record Record
	var created bool
	err = s.immediate(ctx, func(conn *sql.Conn) error {
		if err := initialize(ctx, conn, s.path); err != nil {
			return err
		}
		authority, err := readAuthority(ctx, conn)
		if err != nil {
			return err
		}
		scope := scopedAuthority(authority, c.Scope, c.Kind)
		record, err = readRecord(ctx, conn, scope, c.Key, c.Digest)
		if err == nil && record.Run.Placement != normalized {
			return ErrConflict
		}
		replacing := c.RetiringRun != ""
		if replacing {
			if err != nil {
				return err
			}
			if record.Run.RunID != c.RetiringRun || (record.Kind != "redispatch" && record.Kind != "scheduler") || record.SessionRef != "" && record.SessionRef == c.SessionRef {
				return ErrConflict
			}
			prior, e := loadSubmission(ctx, conn, record)
			if e != nil {
				return e
			}
			if prior.Provider != nil && preparationID == "" {
				return ErrRecovery
			}
			if !prior.Compensated() || prior.RecoveryID != "" {
				return ErrRecovery
			}
			if record.Kind == "scheduler" {
				if preparationID == "" || normalized != "pool" {
					return ErrSchedulerCapacityFence
				}
				if err := schedulerReplacesRetired(ctx, conn, record); err != nil {
					return err
				}
			}
		} else if !errors.Is(err, ErrNotFound) {
			if err == nil && preparationID != "" {
				err = verifyPublishedPreparation(ctx, conn, record, preparationID, escalationID)
			}
			return err
		}
		if err := checkSession(ctx, conn, c.Key, c.SessionRef, ""); err != nil {
			return err
		}
		run := executor.RunAdmission{RunID: mint(), Placement: normalized, PredecessorRunID: c.PredecessorRunID}
		if err := run.Validate(); err != nil {
			return err
		}
		// Bound only newly minted provider keys. Replay keeps the stored key
		// verbatim, including legacy JSON keys already known to a provider.
		prefix := "admission:v1:sha256:"
		fields := []string{scope, c.Kind, c.Key}
		if preparationID != "" {
			prefix = "admission:v2:sha256:"
			fields = append(fields, run.RunID)
		}
		var tuple []byte
		for _, field := range fields {
			tuple = binary.BigEndian.AppendUint64(tuple, uint64(len(field)))
			tuple = append(tuple, field...)
		}
		providerKey := prefix + digest(tuple)
		if replacing {
			_, err = conn.ExecContext(ctx, "UPDATE dispatch_admissions SET run_id=?,predecessor_run_id=?,dispatched_at=NULL,session_ref=?,frozen_request=?,provider_admission_key=? WHERE authority_scope=? AND operation_key=? AND run_id=?", run.RunID, nullableString(run.PredecessorRunID), c.SessionRef, c.FrozenRequest, providerKey, scope, c.Key, c.RetiringRun)
		} else {
			_, err = conn.ExecContext(ctx, `INSERT INTO dispatch_admissions
			(authority_scope,operation_key,operation_kind,input_digest,provider_admission_key,run_id,predecessor_run_id,placement,frozen_request,session_ref)
			VALUES(?,?,?,?,?,?,?,?,?,?)`, scope, c.Key, c.Kind, c.Digest, providerKey, run.RunID, nullableString(run.PredecessorRunID), run.Placement, c.FrozenRequest, c.SessionRef)
		}
		if err != nil {
			return err
		}
		record = Record{Scope: scope, Key: c.Key, Kind: c.Kind, Digest: c.Digest, ProviderAdmissionKey: providerKey, Run: run, FrozenRequest: append([]byte(nil), c.FrozenRequest...), SessionRef: c.SessionRef}
		created = true
		if normalized == "pool" || placement.Named(normalized) {
			if err := enroll(ctx, conn, record); err != nil {
				return err
			}
		}
		if normalized == "pool" && preparationID != "" {
			if err := publishPreparation(ctx, conn, record, preparationID, escalationID); err != nil {
				return err
			}
			if record.Kind == "scheduler" {
				return publishSchedulerCapacity(ctx, conn, record, preparationID)
			}
		}
		return nil
	})
	if err != nil {
		return Record{}, false, err
	}
	return record, created, nil
}

// Stamp records the UTC time of a legacy or ad hoc submission exactly once.
// Receipt-managed pool runs stamp only through BeginGuardedSubmission.
// It proves no provider acceptance and allocates neither a run nor an attempt.
func (s *Store) Stamp(ctx context.Context, r Record, now time.Time) (executor.RunAdmission, error) {
	if now.IsZero() {
		return executor.RunAdmission{}, errors.New("dispatch timestamp is required")
	}
	var run executor.RunAdmission
	err := s.immediate(ctx, func(conn *sql.Conn) error {
		if err := refuseGuardedIdentityMutation(ctx, conn, r); err != nil {
			return err
		}
		var session string
		err := conn.QueryRowContext(ctx, "SELECT session_ref FROM dispatch_admissions WHERE authority_scope=? AND operation_key=? AND input_digest=? AND run_id=?", r.Scope, r.Key, r.Digest, r.Run.RunID).Scan(&session)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrConflict
		}
		if err != nil {
			return err
		}
		if session != r.SessionRef {
			return ErrConflict
		}
		if err := checkSession(ctx, conn, r.Key, session, r.Run.RunID); err != nil {
			return err
		}
		var stored string
		err = conn.QueryRowContext(ctx, `UPDATE dispatch_admissions SET dispatched_at=COALESCE(dispatched_at,?)
			WHERE authority_scope=? AND operation_key=? AND input_digest=? AND run_id=? RETURNING dispatched_at`,
			timefmt.Format(now), r.Scope, r.Key, r.Digest, r.Run.RunID).Scan(&stored)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrConflict
		}
		if err != nil {
			return err
		}
		when, err := timefmt.Parse(stored)
		if err != nil {
			return err
		}
		run = r.Run
		run.DispatchedAt = when.UTC()
		return run.Validate()
	})
	return run, err
}

func scopedAuthority(parts ...string) string {
	encoded, _ := json.Marshal(parts) // A string slice has no unsupported JSON values.
	return string(encoded)
}

func nullableString(value string) any {
	if value == "" {
		return nil
	}
	return value
}

func readAuthority(ctx context.Context, conn journalTransaction) (string, error) {
	var version, authority string
	if err := conn.QueryRowContext(ctx, `SELECT value FROM _dispatch_admission_meta WHERE key='schema_version'`).Scan(&version); err != nil {
		return "", err
	}
	if version != schemaVersion && version != adhoclease.LegacySchemaVersion && version != adhoclease.IssuerSchemaVersion {
		return "", adhocEnrollmentRecovery(fmt.Errorf("unsupported dispatch admission schema marker %q", version))
	}
	if err := conn.QueryRowContext(ctx, `SELECT value FROM _dispatch_admission_meta WHERE key='authority_id'`).Scan(&authority); err != nil {
		return "", err
	}
	if authority == "" {
		return "", adhocEnrollmentRecovery(errors.New("dispatch admission authority identity is missing"))
	}
	return authority, nil
}

func initialize(ctx context.Context, conn *sql.Conn, path string) error {
	if ready, err := schemaReady(ctx, conn); err != nil {
		return err
	} else if ready {
		// Capacity evidence still requires its owner's full definition check;
		// readiness does not authorize repairing a lost index or history fence.
		if err := initializeSchedulerCapacity(ctx, conn); err != nil {
			return err
		}
		return nil
	}

	if _, err := conn.ExecContext(ctx, schema); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO _dispatch_admission_meta(key,value) VALUES('schema_version',?) ON CONFLICT(key) DO NOTHING`, schemaVersion); err != nil {
		return err
	}
	var authority string
	err := conn.QueryRowContext(ctx, `SELECT value FROM _dispatch_admission_meta WHERE key='authority_id'`).Scan(&authority)
	if errors.Is(err, sql.ErrNoRows) {
		authority = uuid.NewString()
		if _, err = conn.ExecContext(ctx, `INSERT INTO _dispatch_admission_meta(key,value) VALUES('authority_id',?)`, authority); err == nil {
			err = adhoclease.InitializeAttachmentProvenance(ctx, conn, path, authority)
		}
	}
	if err != nil {
		return err
	}
	if err := adhoclease.InitializeSchema(ctx, conn); err != nil {
		return err
	}
	if err := initializeSubmissions(ctx, conn); err != nil {
		return err
	}
	if err := initializeProvider(ctx, conn); err != nil {
		return err
	}
	if err := initializeSchedulerCapacity(ctx, conn); err != nil {
		return err
	}
	return initializePlacementObservations(ctx, conn)
}

func readRecord(ctx context.Context, conn journalTransaction, scope, key, digest string) (Record, error) {
	r := Record{Scope: scope, Key: key}
	var predecessor, dispatched sql.NullString
	err := conn.QueryRowContext(ctx, `SELECT operation_kind,input_digest,provider_admission_key,run_id,predecessor_run_id,placement,dispatched_at,frozen_request,session_ref
		FROM dispatch_admissions WHERE authority_scope=? AND operation_key=?`, scope, key).Scan(
		&r.Kind, &r.Digest, &r.ProviderAdmissionKey, &r.Run.RunID, &predecessor, &r.Run.Placement, &dispatched, &r.FrozenRequest, &r.SessionRef)
	if errors.Is(err, sql.ErrNoRows) {
		return Record{}, ErrNotFound
	}
	if err != nil {
		return Record{}, err
	}
	if r.Digest != digest {
		return Record{}, ErrConflict
	}
	r.Run.PredecessorRunID = predecessor.String
	if dispatched.Valid {
		r.Run.DispatchedAt, err = timefmt.Parse(dispatched.String)
		if err != nil {
			return Record{}, err
		}
		r.Run.DispatchedAt = r.Run.DispatchedAt.UTC()
	}
	return r, r.Run.Validate()
}

// DeleteIfRunMatches retires a compensated legacy pool candidate. Receipt-managed
// identity stays in the journal and can only advance through guarded publication.
// Callers must confirm
// every required cleanup before calling; a stale handle cannot delete a new run.
func (s *Store) DeleteIfRunMatches(ctx context.Context, r Record) (bool, error) {
	matched := false
	err := s.immediate(ctx, func(conn *sql.Conn) error {
		if err := initialize(ctx, conn, s.path); err != nil {
			return err
		}
		if err := refuseGuardedIdentityMutation(ctx, conn, r); err != nil {
			return err
		}
		var session string
		err := conn.QueryRowContext(ctx, `DELETE FROM dispatch_admissions
   WHERE authority_scope=? AND operation_key=? AND run_id=? AND input_digest=?
    AND provider_admission_key=? AND operation_kind=? AND placement='pool' AND session_ref=?
   RETURNING session_ref`, r.Scope, r.Key, r.Run.RunID, r.Digest, r.ProviderAdmissionKey, r.Kind, r.SessionRef).Scan(&session)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if session != "" {
			if _, err := conn.ExecContext(ctx, "INSERT INTO dispatch_admission_session_fences(session_hash,retiring_run,source) VALUES(?,?,'journal') ON CONFLICT(session_hash) DO NOTHING", sessionHash(session), r.Run.RunID); err != nil {
				return err
			}
		}
		matched = true
		return nil
	})
	if err != nil {
		return false, err
	}
	return matched, nil
}

func refuseGuardedIdentityMutation(ctx context.Context, c journalTransaction, r Record) error {
	v, err := loadSubmission(ctx, c, r)
	if errors.Is(err, ErrLegacy) {
		return nil
	}
	if err != nil {
		return err
	}
	if v.Provider != nil {
		return ErrRecovery
	}
	return nil
}

// schemaReady is called only inside the existing writer transaction. Missing or
// outdated structure takes the original initializer, including its refusals and
// migrations. No operation authority is inferred from these schema-only reads.
func schemaReady(ctx context.Context, conn *sql.Conn) (bool, error) {
	ready, err := adhoclease.SchemaObjectsReady(ctx, conn, schema, submissionSchema, providerSchema, providerEvidenceSchema, schedulerCapacitySchema, placementObservationSchema)
	if err != nil || !ready {
		return false, err
	}
	ready, err = adhoclease.SchemaReady(ctx, conn)
	if err != nil || !ready {
		return false, err
	}
	markers := map[string]string{
		"submission_schema_version":         submissionSchemaVersion,
		"provider_schema_version":           providerSchemaVersion,
		"scheduler_capacity_schema_version": schedulerCapacitySchemaVersion,
		placementObservationSchemaKey:       placementObservationSchemaVersion,
	}
	for key, expected := range markers {
		var value string
		err := conn.QueryRowContext(ctx, "SELECT value FROM _dispatch_admission_meta WHERE key=?", key).Scan(&value)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if value != expected {
			return false, nil
		}
	}
	var authority string
	err = conn.QueryRowContext(ctx, "SELECT value FROM _dispatch_admission_meta WHERE key='authority_id'").Scan(&authority)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return authority != "", err
}
