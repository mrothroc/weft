package poolstore

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"

	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/daemon/fleetssh"
)

type EnrollmentFence struct {
	ProjectRoot, EnrollmentID string
	Revision, AuthorityEpoch  uint64
}

type PendingEnrollment struct {
	Base        EnrollmentFence
	Revision    uint64
	CandidateID string

	// Re-enrollment is a proof-first proposal. Only key rotations have a
	// durable candidate, and use the same handle after reopening the store.
	reenrollment *EnrollRequest
}

type rotationCandidate struct {
	file, fingerprint, stagedAt string
}

func (candidate rotationCandidate) id() string {
	raw, _ := json.Marshal([3]string{candidate.file, candidate.fingerprint, candidate.stagedAt})
	return fmt.Sprintf("%x", sha256.Sum256(raw))
}

func (s *Store) StageEnrollment(ctx context.Context, base EnrollmentFence, req EnrollRequest) (PendingEnrollment, error) {
	refusal := &FleetRefusal{Code: fleetMismatch}
	if base.ProjectRoot != s.root || req.ProjectRoot != s.root || req.EnrollmentID != base.EnrollmentID ||
		!validFleetRevision(base.Revision) || !validFleetRevision(base.Revision+1) {
		return PendingEnrollment{}, refusal
	}
	if err := validateEnrollmentRequest(req); err != nil {
		return PendingEnrollment{}, err
	}
	pending := PendingEnrollment{Base: base, Revision: base.Revision + 1}
	err := s.immediate(ctx, func(ctx context.Context, conn *sql.Conn) error {
		record, err := checkEnrollmentFence(ctx, conn, base)
		if err != nil {
			return err
		}
		if req.WorkerID != record.WorkerID {
			return refusal
		}
		if record.State == "revoked" || req.NativeScopeID != record.NativeScopeID {
			if record.State == "rotating" {
				return refusal
			}
			req.HostKeyFingerprints = slices.Clone(req.HostKeyFingerprints)
			req.Engines = slices.Clone(req.Engines)
			raw, err := json.Marshal(req)
			if err != nil {
				return err
			}
			pending.reenrollment = &req
			pending.CandidateID = fmt.Sprintf("%x", sha256.Sum256(raw))
			return nil
		}
		if req.IdentityFingerprint == record.IdentityFingerprint {
			return refusal
		}

		candidate := rotationCandidate{req.IdentityFile, req.IdentityFingerprint, timefmt.Format(s.now())}
		if record.State == "rotating" {
			staged, err := readRotationCandidate(ctx, conn, base)
			if err != nil {
				return err
			}
			if staged.file != candidate.file || staged.fingerprint != candidate.fingerprint {
				return refusal
			}
			candidate = staged
		} else {
			result, err := conn.ExecContext(ctx, `UPDATE pool_fleet_enrollments SET state='rotating',
				candidate_identity_file=?,candidate_identity_fingerprint=?,candidate_staged_at=?
				WHERE project_root=? AND enrollment_id=? AND revision=? AND state='active'`,
				candidate.file, candidate.fingerprint, candidate.stagedAt, base.ProjectRoot, base.EnrollmentID, base.Revision)
			if err := requireChanged(result, err, refusal); err != nil {
				return err
			}
		}
		pending.CandidateID = candidate.id()
		return nil
	})
	if err != nil {
		return PendingEnrollment{}, err
	}
	return pending, nil
}

func readRotationCandidate(ctx context.Context, conn *sql.Conn, base EnrollmentFence) (rotationCandidate, error) {
	var candidate rotationCandidate
	err := conn.QueryRowContext(ctx, `SELECT candidate_identity_file,candidate_identity_fingerprint,candidate_staged_at
		FROM pool_fleet_enrollments WHERE project_root=? AND enrollment_id=? AND revision=? AND state='rotating'`,
		base.ProjectRoot, base.EnrollmentID, base.Revision).Scan(&candidate.file, &candidate.fingerprint, &candidate.stagedAt)
	return candidate, err
}

func (s *Store) CompleteEnrollmentProof(ctx context.Context, pending PendingEnrollment, proof fleetssh.ReadinessResult, proofErr error) (Enrollment, error) {
	return s.finishEnrollmentProof(ctx, pending, proof, proofErr, false)
}

func (s *Store) AbortEnrollmentProof(ctx context.Context, pending PendingEnrollment) error {
	_, err := s.finishEnrollmentProof(ctx, pending, fleetssh.ReadinessResult{}, nil, true)
	return err
}

func (s *Store) finishEnrollmentProof(ctx context.Context, pending PendingEnrollment, proof fleetssh.ReadinessResult, proofErr error, abort bool) (Enrollment, error) {
	base := pending.Base
	refusal := &FleetRefusal{Code: fleetMismatch}
	if base.ProjectRoot != s.root || !validFleetRevision(pending.Revision) || pending.Revision != base.Revision+1 {
		return Enrollment{}, refusal
	}
	var promoted Enrollment
	var rejected error
	err := s.immediate(ctx, func(ctx context.Context, conn *sql.Conn) error {
		record, err := checkEnrollmentFence(ctx, conn, base)
		if err != nil {
			return err
		}
		rejected = proofErr
		at := timefmt.Format(s.now())
		if next := pending.reenrollment; next != nil {
			raw, err := json.Marshal(next)
			if err != nil {
				return err
			}
			if pending.CandidateID != fmt.Sprintf("%x", sha256.Sum256(raw)) || record.State == "rotating" {
				return refusal
			}
			if abort || rejected != nil {
				return nil
			}
			if proof.ScopeID != next.NativeScopeID || proof.Build != next.ExpectedBuild {
				return refusal
			}
			if err := promoteReenrollment(ctx, conn, pending, record.State, at); err != nil {
				return err
			}
		} else {
			if record.State != "rotating" {
				return refusal
			}
			candidate, err := readRotationCandidate(ctx, conn, base)
			if err != nil {
				return err
			}
			if candidate.id() != pending.CandidateID {
				return refusal
			}
			if !abort && rejected == nil && (proof.ScopeID != record.NativeScopeID || proof.Build != record.ExpectedBuild) {
				rejected = refusal
			}
			if abort || rejected != nil {
				return clearRotationCandidate(ctx, conn, base, candidate)
			}
			if err := promoteRotation(ctx, conn, pending, candidate, at); err != nil {
				return err
			}
		}
		promoted, err = scanEnrollment(conn.QueryRowContext(ctx, selectEnrollment+" WHERE project_root=? AND enrollment_id=?",
			base.ProjectRoot, base.EnrollmentID))
		return err
	})
	if err != nil {
		return Enrollment{}, err
	}
	return promoted, rejected
}

const rotationCandidateCAS = `WHERE project_root=? AND enrollment_id=? AND revision=? AND state='rotating'
	AND candidate_identity_file=? AND candidate_identity_fingerprint=? AND candidate_staged_at=?`

func clearRotationCandidate(ctx context.Context, conn *sql.Conn, base EnrollmentFence, candidate rotationCandidate) error {
	result, err := conn.ExecContext(ctx, `UPDATE pool_fleet_enrollments SET state='active',
		candidate_identity_file=NULL,candidate_identity_fingerprint=NULL,candidate_staged_at=NULL `+rotationCandidateCAS,
		base.ProjectRoot, base.EnrollmentID, base.Revision, candidate.file, candidate.fingerprint, candidate.stagedAt)
	return requireChanged(result, err, &FleetRefusal{Code: fleetMismatch})
}

func promoteRotation(ctx context.Context, conn *sql.Conn, pending PendingEnrollment, candidate rotationCandidate, at string) error {
	base := pending.Base
	result, err := conn.ExecContext(ctx, `UPDATE pool_fleet_enrollments SET state='active', revision=?,
		identity_file=candidate_identity_file, identity_fingerprint=candidate_identity_fingerprint, updated_at=?,
		candidate_identity_file=NULL,candidate_identity_fingerprint=NULL,candidate_staged_at=NULL `+rotationCandidateCAS,
		pending.Revision, at, base.ProjectRoot, base.EnrollmentID, base.Revision, candidate.file, candidate.fingerprint, candidate.stagedAt)
	if err := requireChanged(result, err, &FleetRefusal{Code: fleetMismatch}); err != nil {
		return err
	}
	return drainRotatedSessions(ctx, conn, base, at)
}

func promoteReenrollment(ctx context.Context, conn *sql.Conn, pending PendingEnrollment, state, at string) error {
	base, next := pending.Base, pending.reenrollment
	fingerprints, err := json.Marshal(next.HostKeyFingerprints)
	if err != nil {
		return err
	}
	engines, err := json.Marshal(next.Engines)
	if err != nil {
		return err
	}
	result, err := conn.ExecContext(ctx, `UPDATE pool_fleet_enrollments SET state='active', revision=?, revoked_at=NULL,
		host=?,port=?,login=?,host_key_fingerprints=?,pin_file=?,pin_digest=?,identity_file=?,identity_fingerprint=?,
		launcher_profile=?,expected_build=?,expected_contract=?,capacity=?,engines_json=?,native_scope_id=?,updated_at=?,updated_by=?
		WHERE project_root=? AND enrollment_id=? AND revision=? AND state=?`,
		pending.Revision, next.Host, next.Port, next.Login, string(fingerprints), next.PinFile, next.PinDigest,
		next.IdentityFile, next.IdentityFingerprint, next.LauncherProfile, next.ExpectedBuild, next.ExpectedContract,
		next.Capacity, string(engines), next.NativeScopeID, at, next.UpdatedBy,
		base.ProjectRoot, base.EnrollmentID, base.Revision, state)
	if err := requireChanged(result, err, &FleetRefusal{Code: fleetMismatch}); err != nil {
		return err
	}
	_, err = fenceEnrollmentSessions(ctx, conn, base)
	return err
}
