package poolstore

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/timefmt"
)

type WorkerSession struct {
	ProjectRoot     string
	WorkerID        string
	SessionInstance string
}

type Registration struct {
	WorkerSession
	Target   string
	Engines  []string
	Capacity int
	Fleet    *FleetRegistration `json:",omitempty"`
}

type FleetRegistration struct {
	EnrollmentID   string
	Revision       uint64
	AuthorityEpoch uint64
	NativeScopeID  string
}

type AcquireNextRequest struct {
	WorkerSession
	OperationKey string
	TTL          time.Duration
	TasklessOnly bool
}

type Offer struct {
	Run         Run
	Grant       Grant
	ExecutionID string
}

// Operations require a pool_runs foreign key. Reserve an archived, ineligible
// anchor per session for its immutable settings and registration-scoped retries.
const workerSessionPrefix = "pool-worker-session/"

func (session WorkerSession) rowKey() string {
	raw, _ := json.Marshal(session)
	return fmt.Sprintf("%s%x", workerSessionPrefix, sha256.Sum256(raw))
}

func (s *Store) validateSession(session WorkerSession) error {
	if session.ProjectRoot != s.root || !validText(session.WorkerID, session.SessionInstance) {
		return fmt.Errorf("%w: registration requires the store's canonical root, worker and session", ErrInvalid)
	}
	return nil
}

func (s *Store) Register(ctx context.Context, reg Registration) error {
	if err := s.validateSession(reg.WorkerSession); err != nil {
		return err
	}
	if !validText(reg.Target) || reg.Capacity < 1 || len(reg.Engines) == 0 || !validText(reg.Engines...) {
		return fmt.Errorf("%w: registration requires target, engine inventory and positive capacity", ErrInvalid)
	}
	reg.Engines = slices.Clone(reg.Engines)
	slices.Sort(reg.Engines)
	reg.Engines = slices.Compact(reg.Engines)
	row := reg.rowKey()
	op, err := newOperation(row, "worker-session", reg.SessionInstance, reg)
	if err != nil {
		return err
	}
	return s.immediate(ctx, func(ctx context.Context, conn *sql.Conn) error {
		var enrollmentID, scope, admission any
		var revision, epoch any
		if fleet := reg.Fleet; fleet != nil {
			if err := checkFleetRegistration(ctx, conn, reg); err != nil {
				return err
			}
			enrollmentID, revision, epoch, scope, admission = fleet.EnrollmentID, fleet.Revision, fleet.AuthorityEpoch, fleet.NativeScopeID, "open"
		}
		if _, found, err := loadReceipt[Registration](ctx, conn, op); err != nil || found {
			if err != nil {
				return err
			}
			_, err = openRegistration(ctx, conn, reg.WorkerSession)
			return err
		}
		at := timefmt.Format(s.now())
		if _, err := conn.ExecContext(ctx, `INSERT INTO pool_runs
			(row_key,legacy_key,request,created_at,terminal_at,status)
			VALUES (?,?,X'',?,?,'archived_identity_required')`, row, row, at, at); err != nil {
			return err
		}
		result, err := conn.ExecContext(ctx, `INSERT INTO pool_workers
			(row_key,project_root,worker_id,session_instance,last_seen,updated_at,enrollment_id,enrollment_revision,
				authority_epoch,native_scope_id,admission)
			VALUES (?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT DO NOTHING`, row, reg.ProjectRoot, reg.WorkerID, reg.SessionInstance,
			at, at, enrollmentID, revision, epoch, scope, admission)
		if err := requireChanged(result, err, ErrConflict); err != nil {
			return err
		}
		return op.settle(ctx, conn, 0, at, reg)
	})
}

func (s *Store) TransitionAdmission(ctx context.Context, session WorkerSession, revision uint64, from, to string) error {
	if err := s.validateSession(session); err != nil {
		return err
	}
	refusal := &FleetRefusal{Code: "FLEET_ADMISSION_CONFLICT"}
	validEdge := from == "open" && to == "draining" || from == "draining" && to == "fenced"
	if !validEdge || !validFleetRevision(revision) {
		return refusal
	}
	return s.immediate(ctx, func(ctx context.Context, conn *sql.Conn) error {
		result, err := conn.ExecContext(ctx, `UPDATE pool_workers SET admission=?
			WHERE row_key=? AND enrollment_revision=? AND admission=?`, to, session.rowKey(), revision, from)
		return requireChanged(result, err, refusal)
	})
}

// Include older draining sessions. A session beyond the checked enrollment
// revision is outside this observation's authority.
func fenceEnrollmentSessions(ctx context.Context, conn *sql.Conn, fence EnrollmentFence) ([]string, error) {
	rows, err := conn.QueryContext(ctx, `UPDATE pool_workers SET admission='fenced'
		WHERE project_root=? AND enrollment_id=? AND enrollment_revision<=? AND admission<>'fenced'
		RETURNING session_instance`, fence.ProjectRoot, fence.EnrollmentID, fence.Revision)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	instances := []string{}
	for rows.Next() {
		var instance string
		if err := rows.Scan(&instance); err != nil {
			return nil, err
		}
		instances = append(instances, instance)
	}
	slices.Sort(instances)
	return instances, rows.Err()
}

func drainRotatedSessions(ctx context.Context, conn *sql.Conn, fence EnrollmentFence, at string) error {
	_, err := conn.ExecContext(ctx, `UPDATE pool_workers AS w SET admission=CASE WHEN EXISTS (
		SELECT 1 FROM pool_grants g JOIN pool_runs r ON r.run_id=g.run_id
		WHERE g.worker_id=w.worker_id AND g.session_instance=w.session_instance
		AND g.retired_at IS NULL AND g.expires_at>? AND r.status='leased'
		AND NOT EXISTS (SELECT 1 FROM pool_operations o WHERE o.run_row=r.row_key AND o.generation=g.generation
			AND o.kind IN ('decline','lease-loss','lease-drained'))
		AND NOT EXISTS (SELECT 1 FROM pool_operations closed WHERE closed.run_row=w.row_key AND closed.kind='worker-close')
		) THEN 'draining' ELSE 'fenced' END
		WHERE w.project_root=? AND w.enrollment_id=? AND w.enrollment_revision<=? AND w.admission<>'fenced'`,
		at, fence.ProjectRoot, fence.EnrollmentID, fence.Revision)
	return err
}

func checkFleetRenewal(ctx context.Context, conn *sql.Conn, grant GrantIdentity) error {
	var admission string
	var revision, epoch uint64
	var committedRevision sql.Null[uint64]
	var state sql.NullString
	var scopeCurrent sql.Null[bool]
	err := conn.QueryRowContext(ctx, `SELECT w.admission,w.enrollment_revision,w.authority_epoch,
		e.revision,e.state,w.native_scope_id=e.native_scope_id
		FROM pool_workers w LEFT JOIN pool_fleet_enrollments e ON e.project_root=w.project_root
			AND e.enrollment_id=w.enrollment_id AND e.worker_id=w.worker_id
		WHERE w.worker_id=? AND w.session_instance=? AND w.enrollment_id IS NOT NULL`,
		grant.WorkerID, grant.SessionInstance).Scan(&admission, &revision, &epoch, &committedRevision, &state, &scopeCurrent)
	if errors.Is(err, sql.ErrNoRows) {
		return nil // Legacy grants can predate worker registration.
	}
	if err != nil {
		return err
	}
	if state.String == "revoked" {
		return errors.Join(ErrStaleGrant, &FleetRefusal{Code: "FLEET_ENROLLMENT_REVOKED"})
	}
	if admission != "open" && admission != "draining" {
		return ErrStaleGrant
	}
	if !scopeCurrent.V || revision > committedRevision.V || (admission == "open" && revision != committedRevision.V) {
		return ErrStaleGrant
	}
	if err := checkFleetEpoch(ctx, conn, epoch); err != nil {
		return errors.Join(ErrStaleGrant, err)
	}
	return nil
}

func openRegistration(ctx context.Context, conn *sql.Conn, session WorkerSession) (Registration, error) {
	var raw []byte
	var version int
	err := conn.QueryRowContext(ctx, `SELECT settings.receipt,settings.envelope_version
		FROM pool_workers w JOIN pool_operations settings
		ON settings.run_row=w.row_key AND settings.kind='worker-session' AND settings.op_key=w.session_instance
		WHERE w.row_key=? AND w.project_root=? AND w.worker_id=? AND w.session_instance=?
		AND NOT EXISTS (SELECT 1 FROM pool_operations closed WHERE closed.run_row=w.row_key AND closed.kind='worker-close')`,
		session.rowKey(), session.ProjectRoot, session.WorkerID, session.SessionInstance).Scan(&raw, &version)
	if errors.Is(err, sql.ErrNoRows) {
		return Registration{}, ErrUnavailable
	}
	if err != nil {
		return Registration{}, err
	}
	var reg Registration
	if version != envelopeVersion || json.Unmarshal(raw, &reg) != nil || reg.WorkerSession != session ||
		reg.Capacity < 1 || !validText(reg.Target) || len(reg.Engines) == 0 || !validText(reg.Engines...) {
		return Registration{}, fmt.Errorf("%w: invalid worker registration envelope", ErrUnavailable)
	}
	return reg, nil
}

func (s *Store) Pulse(ctx context.Context, session WorkerSession) (time.Time, error) {
	if err := s.validateSession(session); err != nil {
		return time.Time{}, err
	}
	var now time.Time
	err := s.immediate(ctx, func(ctx context.Context, conn *sql.Conn) error {
		if _, err := openRegistration(ctx, conn, session); err != nil {
			return err
		}
		now = s.now().UTC()
		at := timefmt.Format(now)
		_, err := conn.ExecContext(ctx, `UPDATE pool_workers SET last_seen=MAX(last_seen,?),updated_at=MAX(updated_at,?) WHERE row_key=?`,
			at, at, session.rowKey())
		return err
	})
	if err != nil {
		return time.Time{}, err
	}
	return now, nil
}

func (s *Store) CloseSession(ctx context.Context, session WorkerSession) error {
	if err := s.validateSession(session); err != nil {
		return err
	}
	op, err := newOperation(session.rowKey(), "worker-close", session.SessionInstance, session)
	if err != nil {
		return err
	}
	return s.immediate(ctx, func(ctx context.Context, conn *sql.Conn) error {
		if _, found, err := loadReceipt[bool](ctx, conn, op); err != nil || found {
			return err
		}
		if _, err := openRegistration(ctx, conn, session); err != nil {
			return err
		}
		return op.settle(ctx, conn, 0, timefmt.Format(s.now()), true)
	})
}

type offerReceipt struct {
	Grant       Grant
	ExecutionID string
}

func (s *Store) AcquireNext(ctx context.Context, req AcquireNextRequest) (Offer, error) {
	if err := s.validateSession(req.WorkerSession); err != nil {
		return Offer{}, err
	}
	if !validText(req.OperationKey) || req.TTL <= 0 {
		return Offer{}, fmt.Errorf("%w: next acquisition requires operation key and positive TTL", ErrInvalid)
	}
	op, err := newOperation(req.rowKey(), "worker-offer", req.OperationKey, req)
	if err != nil {
		return Offer{}, err
	}
	var offer Offer
	err = s.immediate(ctx, func(ctx context.Context, conn *sql.Conn) error {
		reg, err := openRegistration(ctx, conn, req.WorkerSession)
		if err != nil {
			return err
		}
		if fleet := reg.Fleet; fleet != nil {
			var admission string
			err := conn.QueryRowContext(ctx, `SELECT admission FROM pool_workers WHERE row_key=? AND enrollment_id=?
				AND enrollment_revision=? AND authority_epoch=? AND native_scope_id=?`,
				req.rowKey(), fleet.EnrollmentID, fleet.Revision, fleet.AuthorityEpoch, fleet.NativeScopeID).Scan(&admission)
			if errors.Is(err, sql.ErrNoRows) {
				return ErrUnavailable
			}
			if err != nil {
				return err
			}
			if admission != "open" {
				return errors.Join(ErrUnavailable, checkFleetRegistration(ctx, conn, reg))
			}
			if err := checkFleetRegistration(ctx, conn, reg); err != nil {
				return err
			}
		}
		now := s.now()
		at := timefmt.Format(now)
		replay, found, err := loadReceipt[offerReceipt](ctx, conn, op)
		if err != nil {
			return err
		}
		if found {
			if err := requireLiveGrant(ctx, conn, replay.Grant.GrantIdentity, at); err != nil {
				return err
			}
			run, err := readRun(ctx, conn, "run_id", replay.Grant.RunID)
			offer = Offer{Run: run, Grant: replay.Grant, ExecutionID: replay.ExecutionID}
			return err
		}
		if err := checkCapacity(ctx, conn, reg, at); err != nil {
			return err
		}
		run, err := nextRoutedRun(ctx, conn, reg, req.TasklessOnly, at)
		if err != nil {
			return err
		}
		grant, err := offerGrant(ctx, conn, run.RowKey, AcquireRequest{
			RunID: run.RunID, WorkerID: reg.WorkerID, SessionInstance: reg.SessionInstance, TTL: req.TTL,
		}, run.Status, now)
		if err != nil {
			return err
		}
		run.Status = "leased"
		offer = Offer{Run: run, Grant: grant, ExecutionID: rand.Text()}
		receipt := offerReceipt{Grant: grant, ExecutionID: offer.ExecutionID}
		acquisition, err := newOperation(run.RowKey, "offer", strconv.FormatInt(grant.Generation, 10), receipt)
		if err != nil {
			return err
		}
		if err := acquisition.settle(ctx, conn, grant.Generation, at, receipt); err != nil {
			return err
		}
		return op.settle(ctx, conn, grant.Generation, at, receipt)
	})
	if err != nil {
		return Offer{}, err
	}
	return offer, nil
}

func checkCapacity(ctx context.Context, conn *sql.Conn, reg Registration, at string) error {
	var used int
	err := conn.QueryRowContext(ctx, `SELECT count(*) FROM (
		SELECT r.row_key,g.generation FROM pool_grants g JOIN pool_runs r ON r.run_id=g.run_id
		WHERE g.worker_id=? AND g.retired_at IS NULL AND (g.expires_at>? OR EXISTS (
			SELECT 1 FROM pool_operations o WHERE o.run_row=r.row_key AND o.generation=g.generation
			AND (o.kind IN ('ack','terminal-hold','lease-loss','lease-drained') OR o.receipt IS NULL)))
		UNION
		SELECT run_row,generation FROM pool_process_holds WHERE worker_id=? AND capacity_state='held')`,
		reg.WorkerID, at, reg.WorkerID).Scan(&used)
	if err == nil && used >= reg.Capacity {
		return ErrUnavailable
	}
	return err
}

// taskEffectPending also fences sibling occurrences for the same task.
const taskEffectPending = `EXISTS (
	SELECT 1 FROM pool_operations o JOIN pool_runs related ON related.row_key=o.run_row
	WHERE o.receipt IS NULL AND (related.row_key=pool_runs.row_key OR related.task_ref=pool_runs.task_ref))`

func nextRoutedRun(ctx context.Context, conn *sql.Conn, reg Registration, tasklessOnly bool, at string) (Run, error) {
	engines, err := json.Marshal(reg.Engines)
	if err != nil {
		return Run{}, err
	}
	run, err := scanRun(conn.QueryRowContext(ctx, `SELECT `+runColumns+`, `+requiredEngine+` FROM pool_runs
		WHERE target=? AND `+requiredEngine+` IN (SELECT value FROM json_each(?))
		AND (NOT ? OR task_ref IS NULL) AND NOT `+taskEffectPending+`
		AND (status='pending' OR (status='leased' AND EXISTS (
			SELECT 1 FROM pool_grants g WHERE g.run_id=pool_runs.run_id AND g.retired_at IS NULL AND g.expires_at<=?
			AND NOT EXISTS (SELECT 1 FROM pool_operations ack WHERE ack.run_row=pool_runs.row_key
				AND ack.generation=g.generation AND ack.kind IN ('ack','lease-loss','lease-drained')))))
		AND NOT EXISTS (SELECT 1 FROM pool_process_holds h WHERE h.run_row=pool_runs.row_key AND h.capacity_state='held')
		ORDER BY priority DESC,created_at,row_key LIMIT 1`, reg.Target, string(engines), tasklessOnly, at))
	return run, err
}

func requireChanged(result sql.Result, err, refusal error) error {
	if err != nil {
		return err
	}
	changed, err := result.RowsAffected()
	if err == nil && changed != 1 {
		return refusal
	}
	return err
}

// SessionLosses reports targeted loss for current offers whose authority has
// lapsed. Pulse and this inspection never extend a grant.
func (s *Store) SessionLosses(ctx context.Context, session WorkerSession, now time.Time) ([]executor.LeaseLoss, error) {
	if err := s.validateSession(session); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT o.receipt,o.envelope_version,r.row_key,COALESCE(r.task_ref,''),r.status
		FROM pool_grants g JOIN pool_runs r ON r.run_id=g.run_id
		JOIN pool_operations o ON o.run_row=r.row_key AND o.generation=g.generation AND o.kind='offer'
		WHERE g.worker_id=? AND g.session_instance=? AND g.retired_at IS NULL AND g.expires_at<=?
		AND NOT EXISTS (SELECT 1 FROM pool_operations declined WHERE declined.run_row=r.row_key
			AND declined.generation=g.generation AND declined.kind='decline')
		ORDER BY r.row_key`, session.WorkerID, session.SessionInstance, timefmt.Format(now))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var losses []executor.LeaseLoss
	for rows.Next() {
		var raw []byte
		var version int
		var token, task, status string
		if err := rows.Scan(&raw, &version, &token, &task, &status); err != nil {
			return nil, err
		}
		var receipt offerReceipt
		if version != envelopeVersion || json.Unmarshal(raw, &receipt) != nil ||
			!receipt.Grant.valid() || !validText(receipt.ExecutionID) {
			return nil, ErrUnavailable
		}
		reason := executor.LeaseLossExpired
		if status == "cancelled" {
			reason = executor.LeaseLossCancelled
		}
		losses = append(losses, executor.LeaseLoss{
			ExecutionID: receipt.ExecutionID, TaskID: task, ObservedAt: now, Reason: reason,
			Lease: executor.LeaseRef{Token: token, Generation: strconv.FormatInt(receipt.Grant.Generation, 10)},
		})
	}
	return losses, rows.Err()
}
