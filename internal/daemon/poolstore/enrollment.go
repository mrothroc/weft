package poolstore

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/daemon/fleetssh"
)

const (
	fleetMismatch   = "FLEET_ENROLLMENT_MISMATCH"
	scopeChangeKind = "fleet-scope-changed"
)

type FleetRefusal struct {
	Code    string
	message string
}

func (r *FleetRefusal) Error() string {
	if r.message != "" {
		return r.Code + ": " + r.message
	}
	return r.Code
}
func (r *FleetRefusal) ErrorCode() string { return r.Code }

type scopeObservation struct {
	EnrollmentID   string `json:"enrollment_id"`
	Revision       uint64 `json:"enrollment_revision"`
	CommittedScope string `json:"committed_scope"`
	ObservedScope  string `json:"observed_scope"`
}

type ScopeChangeReceipt struct {
	scopeObservation
	FencedSessions []string `json:"fenced_sessions"`
	ObservedAt     string   `json:"observed_at"`
}

func scopeChangeOperation(project string, observation scopeObservation) (operation, error) {
	key := fmt.Sprintf("%d/%s", observation.Revision, observation.ObservedScope)
	return enrollmentOperation(project, observation.EnrollmentID, scopeChangeKind, key, observation)
}

// enrollmentOperation keys an enrollment-level receipt in pool_operations
// under one archived pool_runs anchor per project and enrollment.
func enrollmentOperation(project, enrollmentID, kind, key string, req any) (operation, error) {
	anchor, err := json.Marshal([2]string{project, enrollmentID})
	if err != nil {
		return operation{}, err
	}
	row := fmt.Sprintf("%sfleet-enrollment/%x", workerSessionPrefix, sha256.Sum256(anchor))
	return newOperation(row, kind, key, req)
}

func anchorEnrollmentOperation(ctx context.Context, conn *sql.Conn, op operation, at string) error {
	_, err := conn.ExecContext(ctx, `INSERT INTO pool_runs
		(row_key,legacy_key,request,created_at,terminal_at,status)
		VALUES (?,?,X'',?,?,'archived_identity_required') ON CONFLICT DO NOTHING`,
		op.rowKey, op.rowKey, at, at)
	return err
}

func (s *Store) OnScopeChanged(ctx context.Context, snapshot fleetssh.Enrollment, change fleetssh.ScopeChanged) error {
	_, err := s.RecordScopeChange(ctx, snapshot, change)
	return err
}

// RecordScopeChange fences sessions and settles the observation in one writer.
// The coordinator amendment leaves the committed selector available for a new
// session that proves the original scope.
func (s *Store) RecordScopeChange(ctx context.Context, snapshot fleetssh.Enrollment, change fleetssh.ScopeChanged) (ScopeChangeReceipt, error) {
	if snapshot.Project != s.root || snapshot.NativeOrigin != change.ExpectedScopeID ||
		change.ExpectedScopeID == change.PresentedScopeID || !validEnrollmentDigest(change.PresentedScopeID) {
		return ScopeChangeReceipt{}, &FleetRefusal{Code: fleetMismatch}
	}
	fence := EnrollmentFence{snapshot.Project, snapshot.ID, snapshot.Revision, snapshot.AuthorityEpoch}
	observation := scopeObservation{
		EnrollmentID: snapshot.ID, Revision: snapshot.Revision,
		CommittedScope: change.ExpectedScopeID, ObservedScope: change.PresentedScopeID,
	}
	op, err := scopeChangeOperation(s.root, observation)
	if err != nil {
		return ScopeChangeReceipt{}, err
	}
	var receipt ScopeChangeReceipt
	err = s.immediate(ctx, func(ctx context.Context, conn *sql.Conn) error {
		record, err := checkEnrollmentFence(ctx, conn, fence)
		if err != nil {
			return err
		}
		if record.State == "revoked" || record.NativeScopeID != observation.CommittedScope ||
			record.WorkerID != snapshot.Worker.Identity.WorkerID {
			return &FleetRefusal{Code: fleetMismatch}
		}
		replay, found, err := loadReceipt[ScopeChangeReceipt](ctx, conn, op)
		if err != nil || found {
			receipt = replay
			return err
		}
		at := timefmt.Format(s.now())
		if err := anchorEnrollmentOperation(ctx, conn, op, at); err != nil {
			return err
		}
		instances, err := fenceEnrollmentSessions(ctx, conn, fence)
		if err != nil {
			return err
		}
		receipt = ScopeChangeReceipt{scopeObservation: observation, FencedSessions: instances, ObservedAt: at}
		return op.settle(ctx, conn, 0, at, receipt)
	})
	if err != nil {
		return ScopeChangeReceipt{}, err
	}
	return receipt, nil
}

var _ fleetssh.ScopeChangeObserver = (*Store)(nil)

func validFleetRevision(revision uint64) bool {
	return revision > 0 && revision <= math.MaxInt64
}

func checkFleetEpoch(ctx context.Context, conn *sql.Conn, epoch uint64) error {
	stored, err := metadata(ctx, conn, "authority_epoch")
	if err != nil {
		return err
	}
	current, err := strconv.ParseUint(stored, 10, 64)
	if err != nil {
		return err
	}
	if epoch == 0 || epoch != current {
		return &FleetRefusal{Code: fleetMismatch}
	}
	return nil
}

func readFleetEnrollment(ctx context.Context, conn *sql.Conn, project, id string) (Enrollment, error) {
	record, err := scanEnrollment(conn.QueryRowContext(ctx, selectEnrollment+" WHERE project_root=? AND enrollment_id=?",
		project, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Enrollment{}, &FleetRefusal{Code: fleetMismatch}
	}
	return record, err
}

func checkEnrollmentFence(ctx context.Context, conn *sql.Conn, fence EnrollmentFence) (Enrollment, error) {
	record, err := readFleetEnrollment(ctx, conn, fence.ProjectRoot, fence.EnrollmentID)
	if err != nil {
		return Enrollment{}, err
	}
	if record.Revision != fence.Revision {
		return Enrollment{}, &FleetRefusal{Code: fleetMismatch}
	}
	return record, checkFleetEpoch(ctx, conn, fence.AuthorityEpoch)
}

func checkFleetRegistration(ctx context.Context, conn *sql.Conn, reg Registration) error {
	fleet := reg.Fleet
	// Fleet sessions store these counters as SQLite INTEGERs.
	if !validFleetRevision(fleet.AuthorityEpoch) {
		return &FleetRefusal{Code: fleetMismatch}
	}
	record, err := readFleetEnrollment(ctx, conn, reg.ProjectRoot, fleet.EnrollmentID)
	if err != nil {
		return err
	}
	if record.WorkerID != reg.WorkerID {
		return &FleetRefusal{Code: fleetMismatch}
	}
	if record.State == "revoked" {
		return &FleetRefusal{Code: fleetRevoked}
	}
	if record.Revision != fleet.Revision || record.Capacity != reg.Capacity ||
		!slices.Equal(slices.Compact(slices.Sorted(slices.Values(record.Engines))), reg.Engines) {
		return &FleetRefusal{Code: fleetMismatch}
	}
	if record.NativeScopeID != fleet.NativeScopeID {
		return &FleetRefusal{Code: fleetMismatch, message: (&fleetssh.ScopeChanged{}).Error()}
	}
	return checkFleetEpoch(ctx, conn, fleet.AuthorityEpoch)
}

// EnrollRequest contains enrollment metadata and file references.
type EnrollRequest struct {
	ProjectRoot, EnrollmentID, WorkerID string
	Host, Login                         string
	Port                                int
	HostKeyFingerprints                 []string
	PinFile, PinDigest                  string
	IdentityFile, IdentityFingerprint   string
	LauncherProfile                     string
	ExpectedBuild, ExpectedContract     string
	Capacity                            int
	Engines                             []string
	NativeScopeID, UpdatedBy            string
}

type Enrollment struct {
	EnrollRequest
	Revision             uint64
	State                string
	CreatedAt, UpdatedAt string
	RevokedAt            *string
}

func (s *Store) Enroll(ctx context.Context, req EnrollRequest) (Enrollment, error) {
	if req.ProjectRoot != s.root {
		return Enrollment{}, fmt.Errorf("%w: enrollment project must match the pool store root", ErrInvalid)
	}
	if err := validateEnrollmentRequest(req); err != nil {
		return Enrollment{}, err
	}
	var record Enrollment
	err := s.immediate(ctx, func(ctx context.Context, conn *sql.Conn) error {
		var err error
		record, err = insertEnrollment(ctx, conn, req, timefmt.Format(s.now()))
		return err
	})
	if err != nil {
		return Enrollment{}, err
	}
	return record, nil
}

// insertEnrollment commits revision 1 inside the caller's transaction.
func insertEnrollment(ctx context.Context, conn *sql.Conn, req EnrollRequest, at string) (Enrollment, error) {
	fingerprints, err := json.Marshal(req.HostKeyFingerprints)
	if err != nil {
		return Enrollment{}, err
	}
	engines, err := json.Marshal(req.Engines)
	if err != nil {
		return Enrollment{}, err
	}
	record := Enrollment{EnrollRequest: req, Revision: 1, State: "active", CreatedAt: at, UpdatedAt: at}
	result, err := conn.ExecContext(ctx, `INSERT INTO pool_fleet_enrollments (
		project_root, enrollment_id, worker_id, revision, state, host, port, login,
		host_key_fingerprints, pin_file, pin_digest, identity_file, identity_fingerprint,
		launcher_profile, expected_build, expected_contract, capacity, engines_json,
		native_scope_id, created_at, updated_at, updated_by)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT DO NOTHING`,
		req.ProjectRoot, req.EnrollmentID, req.WorkerID, record.Revision, record.State, req.Host, req.Port, req.Login,
		string(fingerprints), req.PinFile, req.PinDigest, req.IdentityFile, req.IdentityFingerprint,
		req.LauncherProfile, req.ExpectedBuild, req.ExpectedContract, req.Capacity, string(engines),
		req.NativeScopeID, record.CreatedAt, record.UpdatedAt, req.UpdatedBy)
	if err != nil {
		return Enrollment{}, err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return Enrollment{}, err
	}
	if count != 1 {
		return Enrollment{}, fmt.Errorf("%w: worker or enrollment ID already enrolled in this project", ErrConflict)
	}
	return record, nil
}

const selectEnrollment = `SELECT
	project_root, enrollment_id, worker_id, revision, state, host, port, login,
	host_key_fingerprints, pin_file, pin_digest, identity_file, identity_fingerprint,
	launcher_profile, expected_build, expected_contract, capacity, engines_json,
	native_scope_id, created_at, updated_at, revoked_at, updated_by
	FROM pool_fleet_enrollments`

func (s *Store) List(ctx context.Context, project string) ([]Enrollment, error) {
	rows, err := s.db.QueryContext(ctx, selectEnrollment+" WHERE project_root=? ORDER BY worker_id", project)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	records := []Enrollment{}
	for rows.Next() {
		record, err := scanEnrollment(rows)
		if err != nil {
			return nil, err
		}
		records = append(records, record)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return records, nil
}

func (s *Store) Get(ctx context.Context, project, workerID string) (Enrollment, error) {
	record, err := scanEnrollment(s.db.QueryRowContext(ctx, selectEnrollment+" WHERE project_root=? AND worker_id=?", project, workerID))
	if errors.Is(err, sql.ErrNoRows) {
		return Enrollment{}, ErrNotFound
	}
	return record, err
}

func scanEnrollment(row interface{ Scan(...any) error }) (Enrollment, error) {
	var record Enrollment
	var fingerprints, engines string
	err := row.Scan(
		&record.ProjectRoot, &record.EnrollmentID, &record.WorkerID, &record.Revision, &record.State, &record.Host, &record.Port, &record.Login,
		&fingerprints, &record.PinFile, &record.PinDigest, &record.IdentityFile, &record.IdentityFingerprint,
		&record.LauncherProfile, &record.ExpectedBuild, &record.ExpectedContract, &record.Capacity, &engines,
		&record.NativeScopeID, &record.CreatedAt, &record.UpdatedAt, &record.RevokedAt, &record.UpdatedBy)
	if err != nil {
		return Enrollment{}, err
	}
	if err := json.Unmarshal([]byte(fingerprints), &record.HostKeyFingerprints); err != nil {
		return Enrollment{}, errors.New("invalid stored fleet host fingerprints")
	}
	if err := json.Unmarshal([]byte(engines), &record.Engines); err != nil {
		return Enrollment{}, errors.New("invalid stored fleet engines")
	}
	return record, nil
}

func validateEnrollmentRequest(req EnrollRequest) error {
	for _, field := range []struct{ name, value string }{
		{"enrollment ID", req.EnrollmentID}, {"worker ID", req.WorkerID}, {"host", req.Host},
		{"login", req.Login}, {"launcher profile", req.LauncherProfile}, {"expected build", req.ExpectedBuild},
		{"expected contract", req.ExpectedContract}, {"operator", req.UpdatedBy},
	} {
		if !validEnrollmentText(field.value) {
			return fmt.Errorf("%w: invalid %s", ErrInvalid, field.name)
		}
	}
	if req.Port < 1 || req.Port > 65535 || req.Capacity < 1 || len(req.Engines) == 0 {
		return fmt.Errorf("%w: invalid port, capacity or engines", ErrInvalid)
	}
	for _, engine := range req.Engines {
		if !validEnrollmentText(engine) {
			return fmt.Errorf("%w: invalid engine", ErrInvalid)
		}
	}
	for _, path := range []string{req.PinFile, req.IdentityFile} {
		if !filepath.IsAbs(path) || filepath.Clean(path) != path || !validEnrollmentText(path) {
			return fmt.Errorf("%w: invalid key file reference", ErrInvalid)
		}
	}
	for _, value := range []string{req.PinDigest, req.NativeScopeID} {
		if !validEnrollmentDigest(value) {
			return fmt.Errorf("%w: invalid pin digest or native scope", ErrInvalid)
		}
	}
	if len(req.HostKeyFingerprints) == 0 || !validEnrollmentFingerprint(req.IdentityFingerprint) {
		return fmt.Errorf("%w: missing or invalid key fingerprints", ErrInvalid)
	}
	for _, fingerprint := range req.HostKeyFingerprints {
		if !validEnrollmentFingerprint(fingerprint) {
			return fmt.Errorf("%w: invalid host key fingerprint", ErrInvalid)
		}
	}
	return nil
}

func validEnrollmentDigest(value string) bool {
	if len(value) != sha256.Size*2 || value != strings.ToLower(value) {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func validEnrollmentText(value string) bool {
	return strings.TrimSpace(value) != "" && strings.IndexFunc(value, unicode.IsControl) == -1
}

func validEnrollmentFingerprint(value string) bool {
	value, ok := strings.CutPrefix(value, "SHA256:")
	raw, err := base64.RawStdEncoding.DecodeString(value)
	return ok && err == nil && len(raw) == sha256.Size
}
