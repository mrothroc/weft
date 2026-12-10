package poolstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"

	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/daemon/fleetssh"
)

const (
	fleetRevoked      = "FLEET_ENROLLMENT_REVOKED"
	fleetRevokeKind   = "fleet-revoke"
	fleetActivateKind = "fleet-activate"
)

// RevokeRequest names the committed enrollment revision the operator saw.
type RevokeRequest struct {
	ProjectRoot      string `json:"project_root"`
	WorkerID         string `json:"worker_id"`
	ExpectedRevision uint64 `json:"expected_revision"`
	UpdatedBy        string `json:"updated_by"`
}

// RevokeReceipt is the durable result of one revocation. It names every
// client key the operator must remove from the worker host.
type RevokeReceipt struct {
	EnrollmentID              string   `json:"enrollment_id"`
	WorkerID                  string   `json:"worker_id"`
	Revision                  uint64   `json:"revision"`
	AuthorizedKeyFingerprints []string `json:"authorized_key_fingerprints"`
	FencedSessions            []string `json:"fenced_sessions"`
	RevokedAt                 string   `json:"revoked_at"`
}

// AuthorityEpoch reads the pool's current authority epoch for building a
// readiness snapshot. It grants nothing: every writer rechecks the epoch.
func (s *Store) AuthorityEpoch(ctx context.Context) (uint64, error) {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = conn.Close() }()
	stored, err := metadata(ctx, conn, "authority_epoch")
	if err != nil {
		return 0, err
	}
	return strconv.ParseUint(stored, 10, 64)
}

// ActivationReceipt records the proof an enrollment was activated with.
type ActivationReceipt struct {
	EnrollmentID        string   `json:"enrollment_id"`
	WorkerID            string   `json:"worker_id"`
	Revision            uint64   `json:"revision"`
	ProvenScope         string   `json:"proven_scope"`
	ProvenBuild         string   `json:"proven_build"`
	HostKeyFingerprints []string `json:"host_key_fingerprints"`
	IdentityFingerprint string   `json:"identity_fingerprint"`
	ActivatedAt         string   `json:"activated_at"`
}

// Activate commits revision 1 of an enrollment only with a readiness proof
// for the exact proposed scope and build, and writes its receipt in the same
// transaction.
func (s *Store) Activate(ctx context.Context, req EnrollRequest, proof fleetssh.ReadinessResult) (Enrollment, error) {
	if req.ProjectRoot != s.root {
		return Enrollment{}, fmt.Errorf("%w: enrollment project must match the pool store root", ErrInvalid)
	}
	if err := validateEnrollmentRequest(req); err != nil {
		return Enrollment{}, err
	}
	if proof.ScopeID != req.NativeScopeID || proof.Build != req.ExpectedBuild {
		return Enrollment{}, &FleetRefusal{Code: fleetMismatch}
	}
	op, err := enrollmentOperation(s.root, req.EnrollmentID, fleetActivateKind, "1", req)
	if err != nil {
		return Enrollment{}, err
	}
	var record Enrollment
	err = s.immediate(ctx, func(ctx context.Context, conn *sql.Conn) error {
		at := timefmt.Format(s.now())
		var err error
		if record, err = insertEnrollment(ctx, conn, req, at); err != nil {
			return err
		}
		if err := anchorEnrollmentOperation(ctx, conn, op, at); err != nil {
			return err
		}
		return op.settle(ctx, conn, 0, at, ActivationReceipt{
			EnrollmentID: req.EnrollmentID, WorkerID: req.WorkerID, Revision: record.Revision,
			ProvenScope: proof.ScopeID, ProvenBuild: proof.Build, HostKeyFingerprints: req.HostKeyFingerprints,
			IdentityFingerprint: req.IdentityFingerprint, ActivatedAt: at,
		})
	})
	if err != nil {
		return Enrollment{}, err
	}
	return record, nil
}

// PendingRotation returns the handle for the candidate already staged on the
// fenced revision, so an interrupted rotation can be retried or aborted.
func (s *Store) PendingRotation(ctx context.Context, base EnrollmentFence) (PendingEnrollment, error) {
	refusal := &FleetRefusal{Code: fleetMismatch}
	if base.ProjectRoot != s.root || !validFleetRevision(base.Revision) || !validFleetRevision(base.Revision+1) {
		return PendingEnrollment{}, refusal
	}
	var pending PendingEnrollment
	err := s.immediate(ctx, func(ctx context.Context, conn *sql.Conn) error {
		record, err := checkEnrollmentFence(ctx, conn, base)
		if err != nil {
			return err
		}
		if record.State != "rotating" {
			return refusal
		}
		candidate, err := readRotationCandidate(ctx, conn, base)
		if err != nil {
			return err
		}
		pending = PendingEnrollment{Base: base, Revision: base.Revision + 1, CandidateID: candidate.id()}
		return nil
	})
	return pending, err
}

// Revoke compares the expected revision, advances it, marks the enrollment
// revoked, clears any rotation candidate and fences every session of the
// enrollment, including draining ones, in one transaction with its receipt.
// Other enrollments and the global authority epoch are untouched.
func (s *Store) Revoke(ctx context.Context, req RevokeRequest) (RevokeReceipt, error) {
	if req.ProjectRoot != s.root || !validEnrollmentText(req.WorkerID) || !validEnrollmentText(req.UpdatedBy) ||
		!validFleetRevision(req.ExpectedRevision) || !validFleetRevision(req.ExpectedRevision+1) {
		return RevokeReceipt{}, fmt.Errorf("%w: revoke requires the store project, worker, expected revision and operator", ErrInvalid)
	}
	refusal := &FleetRefusal{Code: fleetMismatch}
	var receipt RevokeReceipt
	err := s.immediate(ctx, func(ctx context.Context, conn *sql.Conn) error {
		record, err := scanEnrollment(conn.QueryRowContext(ctx, selectEnrollment+" WHERE project_root=? AND worker_id=?",
			req.ProjectRoot, req.WorkerID))
		if errors.Is(err, sql.ErrNoRows) {
			return refusal
		}
		if err != nil {
			return err
		}
		op, err := enrollmentOperation(s.root, record.EnrollmentID, fleetRevokeKind,
			strconv.FormatUint(req.ExpectedRevision, 10), req)
		if err != nil {
			return err
		}
		replay, found, err := loadReceipt[RevokeReceipt](ctx, conn, op)
		if err != nil || found {
			receipt = replay
			return err
		}
		if record.State == "revoked" {
			return &FleetRefusal{Code: fleetRevoked}
		}
		if record.Revision != req.ExpectedRevision {
			return refusal
		}
		keys := []string{record.IdentityFingerprint}
		var candidate sql.NullString
		if err := conn.QueryRowContext(ctx, `SELECT candidate_identity_fingerprint FROM pool_fleet_enrollments
			WHERE project_root=? AND enrollment_id=?`, record.ProjectRoot, record.EnrollmentID).Scan(&candidate); err != nil {
			return err
		}
		if candidate.Valid {
			keys = append(keys, candidate.String)
		}
		at := timefmt.Format(s.now())
		result, err := conn.ExecContext(ctx, `UPDATE pool_fleet_enrollments SET state='revoked', revision=?,
			revoked_at=?, updated_at=?, updated_by=?,
			candidate_identity_file=NULL, candidate_identity_fingerprint=NULL, candidate_staged_at=NULL
			WHERE project_root=? AND enrollment_id=? AND revision=? AND state<>'revoked'`,
			req.ExpectedRevision+1, at, at, req.UpdatedBy, record.ProjectRoot, record.EnrollmentID, req.ExpectedRevision)
		if err := requireChanged(result, err, refusal); err != nil {
			return err
		}
		if err := anchorEnrollmentOperation(ctx, conn, op, at); err != nil {
			return err
		}
		// Fence through the new revision: no session can carry a later one.
		instances, err := fenceEnrollmentSessions(ctx, conn, EnrollmentFence{
			ProjectRoot: record.ProjectRoot, EnrollmentID: record.EnrollmentID, Revision: req.ExpectedRevision + 1,
		})
		if err != nil {
			return err
		}
		receipt = RevokeReceipt{
			EnrollmentID: record.EnrollmentID, WorkerID: record.WorkerID, Revision: req.ExpectedRevision + 1,
			AuthorizedKeyFingerprints: keys, FencedSessions: instances, RevokedAt: at,
		}
		return op.settle(ctx, conn, 0, at, receipt)
	})
	if err != nil {
		return RevokeReceipt{}, err
	}
	return receipt, nil
}
