package poolstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/core/worker"
)

var (
	ErrProcessRecoveryOriginMismatch     = errors.New("process recovery origin mismatch")
	ErrProcessRecoveryOriginUnverifiable = errors.New("process recovery origin unverifiable")
	ErrProcessRecoveryReceiptNotFound    = errors.New("process recovery receipt not found")
)

// ProcessHold is the operator view of retained capacity and workspace material.
type ProcessHold struct {
	HoldID        string
	Revision      uint64
	RowKey        string `json:"-"` // Internal row identity also serves as the routed lease token.
	LeaseID       string // Public fingerprint of the retained lease binding.
	RunID         string
	TaskRef       string
	Generation    int64
	WorkerID      string
	HostNamespace string
	MaterialRoot  string
	CapacityState string
	MaterialState string
	HeldAt        time.Time
	Drain         daemonproto.ProcessDrain
	Release       *daemonproto.WorkerReleaseHoldResult
}

func insertProcessHold(ctx context.Context, conn *sql.Conn, offer Offer, drain *executor.DrainEvidence, at string) error {
	var root, namespace, worktree string
	err := conn.QueryRowContext(ctx, `SELECT w.project_root,COALESCE(w.native_scope_id,''),
		COALESCE((SELECT d.worktree_path FROM pool_external_effect_pre_entry_decisions d
			WHERE d.run_id=? AND d.lease_token=? AND d.generation=? AND d.project_root=w.project_root),'')
		FROM pool_workers w WHERE w.worker_id=? AND w.session_instance=?`,
		offer.Run.RunID, offer.Grant.LeaseToken, offer.Grant.Generation, offer.Grant.WorkerID, offer.Grant.SessionInstance).
		Scan(&root, &namespace, &worktree)
	if err != nil {
		return err
	}
	host, found, err := firstProcessHost(ctx, conn, offer.Run.RowKey, offer.Grant.Generation)
	if err != nil {
		return err
	}
	if found {
		namespace = host.ScopeID
	}
	if !filepath.IsAbs(worktree) {
		var request struct {
			Contract      executor.TaskContract `json:"contract"`
			WorktreePath  string                `json:"worktree_path"`
			WorkspacePath string                `json:"workspace_path"`
		}
		if json.Unmarshal(offer.Run.Request, &request) == nil {
			for _, path := range []string{request.Contract.WorktreePath, request.WorktreePath, request.WorkspacePath} {
				if filepath.IsAbs(path) {
					worktree = path
					break
				}
			}
		}
	}
	if !filepath.IsAbs(worktree) {
		worktree = root
	}
	retained := daemonproto.ProcessDrain{State: "unknown", Evidence: []execproc.ProcessEvidence{}, Reason: "unavailable"}
	var observed any
	if drain != nil {
		retained.Evidence = append(retained.Evidence, drain.Evidence...)
		retained.Reason = drain.Reason
		observed = at
	}
	binding, err := json.Marshal(offer.ExecutionRef(root).Binding)
	if err != nil {
		return err
	}
	encoded, err := json.Marshal(retained)
	if err != nil {
		return err
	}
	id := uuid.NewSHA1(uuid.NameSpaceOID, []byte(fmt.Sprintf("weft:pool:process-hold:%s:%d", offer.Run.RowKey, offer.Grant.Generation))).String()
	_, err = conn.ExecContext(ctx, `INSERT INTO pool_process_holds(
		hold_id,run_row,generation,retirement_generation,hold_revision,worker_id,host_namespace,
		material_root,capacity_state,material_state,held_at,observed_at,binding_json,process_drain_json)
		VALUES(?,?,?,?,1,?,?,?,'held','held',?,?,?,?)
		ON CONFLICT(run_row,generation) DO NOTHING`, id, offer.Run.RowKey, offer.Grant.Generation, offer.Grant.Generation,
		offer.Grant.WorkerID, namespace, worktree, at, observed, binding, string(encoded))
	return err
}

const processHoldColumns = `h.hold_id,h.hold_revision,h.run_row,r.run_id,COALESCE(r.task_ref,''),
	h.generation,h.worker_id,h.host_namespace,h.material_root,h.capacity_state,h.material_state,
	h.held_at,h.observed_at,h.process_drain_json,h.binding_json`

type retainedProcessHold struct {
	ProcessHold
	observedAt           *time.Time
	retirementGeneration int64
	binding              executor.LeaseBinding
}

func (h *retainedProcessHold) scan(row interface{ Scan(...any) error }, extra ...any) error {
	var heldAt string
	var observedAt sql.NullString
	var drain, binding []byte
	dest := []any{&h.HoldID, &h.Revision, &h.RowKey, &h.RunID, &h.TaskRef, &h.Generation, &h.WorkerID,
		&h.HostNamespace, &h.MaterialRoot, &h.CapacityState, &h.MaterialState, &heldAt, &observedAt, &drain, &binding}
	if err := row.Scan(append(dest, extra...)...); err != nil {
		return err
	}
	if json.Unmarshal(binding, &h.binding) != nil {
		return fmt.Errorf("%w: invalid retained process binding", ErrUnavailable)
	}
	h.LeaseID = worker.LeaseID(h.binding.Lease)
	var err error
	if h.HeldAt, err = timefmt.Parse(heldAt); err != nil {
		return err
	}
	if observedAt.Valid {
		at, err := timefmt.Parse(observedAt.String)
		if err != nil {
			return err
		}
		h.observedAt = &at
	}
	// A settled no-engine-launch proof carries no evidence, as the fail report does.
	h.Drain, err = daemonproto.DecodeWorkerFailProcessDrain(drain)
	return err
}

func readProcessHold(ctx context.Context, conn *sql.Conn, id string) (retainedProcessHold, error) {
	var h retainedProcessHold
	err := h.scan(conn.QueryRowContext(ctx, `SELECT `+processHoldColumns+`,h.retirement_generation
		FROM pool_process_holds h JOIN pool_runs r ON r.row_key=h.run_row WHERE h.hold_id=?`, id),
		&h.retirementGeneration)
	if errors.Is(err, sql.ErrNoRows) {
		return h, ErrNotFound
	}
	return h, err
}

func (s *Store) ListProcessHolds(ctx context.Context) ([]ProcessHold, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+processHoldColumns+`,
		(SELECT o.receipt_json FROM pool_process_recovery_operations o WHERE o.hold_id=h.hold_id AND o.action='release_hold')
		FROM pool_process_holds h JOIN pool_runs r ON r.row_key=h.run_row ORDER BY h.held_at,h.hold_id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	holds := make([]ProcessHold, 0)
	for rows.Next() {
		var h retainedProcessHold
		var raw []byte
		if err := h.scan(rows, &raw); err != nil {
			return nil, err
		}
		if raw != nil {
			receipt, err := daemonproto.DecodeWorkerReleaseHoldResult(raw)
			if err != nil {
				return nil, err
			}
			if h.CapacityState != receipt.Audit.Disposition || receipt.Audit.HoldID != h.HoldID ||
				receipt.Audit.ResultingHoldRevision != h.Revision {
				return nil, fmt.Errorf("%w: process hold and release audit disagree", ErrUnavailable)
			}
			h.Release = &receipt
		}
		holds = append(holds, h.ProcessHold)
	}
	return holds, rows.Err()
}

// ProcessExecutionRef looks up the session for the supplied binding. Launch
// recording authenticates the full resulting reference under its writer.
func (s *Store) ProcessExecutionRef(ctx context.Context, binding executor.LeaseBinding) (ExecutionRef, error) {
	generation, err := strconv.ParseInt(binding.Lease.Generation, 10, 64)
	if err != nil || generation <= 0 || strconv.FormatInt(generation, 10) != binding.Lease.Generation {
		return ExecutionRef{}, ErrStaleGrant
	}
	grant, err := s.GetGrant(ctx, binding.Run.RunID, generation)
	if errors.Is(err, ErrNotFound) {
		return ExecutionRef{}, ErrStaleGrant
	}
	if err != nil {
		return ExecutionRef{}, err
	}
	return ExecutionRef{
		WorkerSession: WorkerSession{ProjectRoot: s.root, WorkerID: grant.WorkerID, SessionInstance: grant.SessionInstance},
		Binding:       binding,
	}, nil
}

func firstProcessHost(ctx context.Context, conn *sql.Conn, row string, generation int64) (daemonproto.ProcessHostIdentity, bool, error) {
	var raw []byte
	err := conn.QueryRowContext(ctx, `SELECT host_json FROM pool_process_launches
		WHERE run_row=? AND generation=? AND phase='launch_pending' ORDER BY rowid LIMIT 1`, row, generation).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return daemonproto.ProcessHostIdentity{}, false, nil
	}
	if err != nil {
		return daemonproto.ProcessHostIdentity{}, false, err
	}
	host, err := daemonproto.DecodeProcessHostIdentity(raw)
	return host, true, err
}

func verifyNoProcessLaunch(ctx context.Context, conn *sql.Conn, offer Offer) error {
	var exists bool
	err := conn.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pool_process_launches WHERE run_row=? AND generation=?)`,
		offer.Run.RowKey, offer.Grant.Generation).Scan(&exists)
	if err == nil && exists {
		return fmt.Errorf("%w: recorded launch contradicts no-engine-launch proof", ErrConflict)
	}
	return err
}

func (s *Store) RecordProcessLaunch(ctx context.Context, ref ExecutionRef, p daemonproto.WorkerProcessRecordParams) (daemonproto.WorkerProcessRecordResult, error) {
	var result daemonproto.WorkerProcessRecordResult
	raw, err := json.Marshal(p)
	if err != nil {
		return result, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	p, err = daemonproto.DecodeWorkerProcessRecordParams(raw)
	if err != nil {
		return result, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	digest, err := daemonproto.DispatchRequestDigest(raw)
	if err != nil {
		return result, err
	}
	err = s.immediate(ctx, func(ctx context.Context, conn *sql.Conn) error {
		offer, err := s.resolveExecution(ctx, conn, ref)
		if err != nil {
			return err
		}
		if !p.Binding.Equal(offer.ExecutionRef(s.root).Binding) {
			return ErrStaleGrant
		}
		var previous string
		err = conn.QueryRowContext(ctx, `SELECT payload_digest FROM pool_process_launches
			WHERE run_row=? AND generation=? AND nonce=? AND phase=?`,
			offer.Run.RowKey, offer.Grant.Generation, p.Record.Nonce, p.Record.Phase).Scan(&previous)
		replay := err == nil
		switch {
		case replay && previous != digest:
			return fmt.Errorf("%w: process launch phase has a different payload", ErrConflict)
		case errors.Is(err, sql.ErrNoRows):
			if err := appendProcessLaunch(ctx, conn, offer, p, digest, timefmt.Format(s.now())); err != nil {
				return err
			}
		case err != nil:
			return err
		}
		result = daemonproto.WorkerProcessRecordResult{Nonce: p.Record.Nonce, Phase: p.Record.Phase, PayloadDigest: digest, Replayed: replay}
		return nil
	})
	if err != nil {
		return daemonproto.WorkerProcessRecordResult{}, err
	}
	return result, nil
}

func appendProcessLaunch(ctx context.Context, conn *sql.Conn, offer Offer, p daemonproto.WorkerProcessRecordParams, digest, at string) error {
	row, generation := offer.Run.RowKey, offer.Grant.Generation
	var held bool
	err := conn.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pool_process_holds WHERE run_row=? AND generation=?)`,
		row, generation).Scan(&held)
	if err != nil {
		return err
	}
	if held {
		return fmt.Errorf("%w: process hold has frozen the launch inventory", ErrConflict)
	}
	host, found, err := firstProcessHost(ctx, conn, row, generation)
	if err != nil {
		return err
	}
	if found {
		if err := checkProcessOrigin(host, p.Host); err != nil {
			return err
		}
	}
	if p.Record.Phase == "launch_pending" {
		if err := requireLiveGrant(ctx, conn, offer.Grant.GrantIdentity, at); err != nil {
			return err
		}
	} else if err := checkProcessLaunchContinuation(ctx, conn, row, generation, p); err != nil {
		return err
	}
	// All three values have already passed the typed request's JSON round trip.
	binding, _ := json.Marshal(p.Binding)
	hostJSON, _ := json.Marshal(p.Host)
	record, _ := json.Marshal(p.Record)
	_, err = conn.ExecContext(ctx, `INSERT INTO pool_process_launches(
		run_row,generation,nonce,phase,binding_json,host_json,record_json,payload_digest,recorded_at)
		VALUES(?,?,?,?,?,?,?,?,?)`, row, generation, p.Record.Nonce, p.Record.Phase, binding, string(hostJSON), string(record), digest, at)
	return err
}

func checkProcessLaunchContinuation(ctx context.Context, conn *sql.Conn, row string, generation int64, p daemonproto.WorkerProcessRecordParams) error {
	var binding, host, running []byte
	var finished bool
	err := conn.QueryRowContext(ctx, `SELECT pending.binding_json,pending.host_json,
		(SELECT record_json FROM pool_process_launches WHERE run_row=? AND generation=? AND nonce=? AND phase='running'),
		EXISTS(SELECT 1 FROM pool_process_launches WHERE run_row=? AND generation=? AND nonce=? AND phase='finished')
		FROM pool_process_launches pending WHERE run_row=? AND generation=? AND nonce=? AND phase='launch_pending'`,
		row, generation, p.Record.Nonce, row, generation, p.Record.Nonce, row, generation, p.Record.Nonce).
		Scan(&binding, &host, &running, &finished)
	if errors.Is(err, sql.ErrNoRows) || finished {
		return fmt.Errorf("%w: process launch has no open pending record", ErrConflict)
	}
	if err != nil {
		return err
	}
	var prior executor.LeaseBinding
	origin, err := daemonproto.DecodeProcessHostIdentity(host)
	if err != nil || json.Unmarshal(binding, &prior) != nil || !prior.Equal(p.Binding) {
		return fmt.Errorf("%w: process launch does not match pending binding", ErrConflict)
	}
	if err := checkProcessOrigin(origin, p.Host); err != nil {
		return err
	}
	if p.Record.Phase == "finished" && running != nil {
		record, err := daemonproto.DecodeProcessLaunchRecord(running)
		if err != nil || record.Evidence.Leader != p.Record.Evidence.Leader {
			return fmt.Errorf("%w: finished process leader does not match running leader", ErrConflict)
		}
	}
	return nil
}

func checkProcessOrigin(expected, actual daemonproto.ProcessHostIdentity) error {
	if expected.DerivationVersion != actual.DerivationVersion {
		return ErrProcessRecoveryOriginUnverifiable
	}
	if expected != actual {
		return ErrProcessRecoveryOriginMismatch
	}
	return nil
}

type processOperation struct {
	action, holdID, principal, intent string
	generation                        int64
	receipt                           []byte
}

func readProcessOperation(ctx context.Context, conn *sql.Conn, id string) (processOperation, error) {
	var op processOperation
	err := conn.QueryRowContext(ctx, `SELECT action,hold_id,principal,intent_digest,generation_fence,receipt_json
		FROM pool_process_recovery_operations WHERE operation_id=?`, id).
		Scan(&op.action, &op.holdID, &op.principal, &op.intent, &op.generation, &op.receipt)
	return op, err
}

func (op processOperation) insert(ctx context.Context, conn *sql.Conn, id string, at time.Time) error {
	_, err := conn.ExecContext(ctx, `INSERT INTO pool_process_recovery_operations(
		operation_id,hold_id,action,principal,intent_digest,generation_fence,receipt_json,recorded_at)
		VALUES(?,?,?,?,?,?,?,?)`, id, op.holdID, op.action, op.principal, op.intent, op.generation, string(op.receipt), timefmt.Format(at))
	return err
}

// ReleaseProcessHold records the sole operator override for retained capacity.
func (s *Store) ReleaseProcessHold(ctx context.Context, p daemonproto.WorkerReleaseHoldParams, actor, actorSource string) (daemonproto.WorkerReleaseHoldResult, error) {
	var result daemonproto.WorkerReleaseHoldResult
	raw, err := json.Marshal(p)
	if err != nil {
		return result, err
	}
	if _, err := daemonproto.DecodeWorkerReleaseHoldParams(raw); err != nil {
		return result, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if strings.TrimSpace(actor) == "" || strings.TrimSpace(actorSource) == "" {
		return result, fmt.Errorf("%w: release requires an authenticated actor and source", ErrInvalid)
	}
	intent, err := processRecoveryDigest(struct {
		Params             daemonproto.WorkerReleaseHoldParams
		Actor, ActorSource string
	}{p, actor, actorSource})
	if err != nil {
		return result, err
	}
	err = s.immediate(ctx, func(ctx context.Context, conn *sql.Conn) error {
		op, err := readProcessOperation(ctx, conn, p.OperationID)
		if err == nil {
			if op.action != "release_hold" || op.intent != intent {
				return fmt.Errorf("%w: operation ID has a different process intent", ErrConflict)
			}
			result, err = daemonproto.DecodeWorkerReleaseHoldResult(op.receipt)
			result.Replayed = true
			return err
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		h, err := readProcessHold(ctx, conn, p.HoldID)
		if err != nil {
			return err
		}
		if h.Revision != p.ExpectedHoldRevision || h.CapacityState != "held" {
			return fmt.Errorf("%w: process hold revision or capacity changed", ErrConflict)
		}
		at := s.now().UTC()
		snapshot := daemonproto.WorkerHoldReleaseSnapshot{
			CapturedAt: at, RetainedObservedAt: h.observedAt, ProcessDrain: h.Drain,
			FreshCensusState: "unavailable", UnavailableReason: "no_authenticated_engine_host_observer",
		}
		digest, err := daemonproto.WorkerHoldReleaseSnapshotDigest(snapshot)
		if err != nil {
			return err
		}
		effect, err := s.retireProcessHoldGrant(ctx, conn, h, at)
		if err != nil {
			return err
		}
		taskID := h.TaskRef
		if taskID == "" {
			// The wire audit requires a subject even for a taskless execution.
			taskID = h.RunID
		}
		result = daemonproto.WorkerReleaseHoldResult{Audit: daemonproto.WorkerHoldReleaseAudit{
			AuditID: uuid.NewString(), OperationID: p.OperationID, Provider: "pool", WorkerID: h.WorkerID,
			HoldID: h.HoldID, ExpectedHoldRevision: h.Revision, ResultingHoldRevision: h.Revision + 1,
			Actor: actor, ActorSource: actorSource, Reason: p.Reason, RecordedAt: at, TaskID: taskID,
			RunID: h.RunID, ExecutionID: h.binding.ExecutionID, LeaseID: h.LeaseID,
			Disposition: "operator_released_unproven", QueueEffect: effect, Snapshot: snapshot, SnapshotDigest: digest,
		}}
		receipt, err := json.Marshal(result)
		if err != nil {
			return err
		}
		if _, err := daemonproto.DecodeWorkerReleaseHoldResult(receipt); err != nil {
			return fmt.Errorf("%w: %v", ErrInvalid, err)
		}
		update, err := conn.ExecContext(ctx, `UPDATE pool_process_holds SET capacity_state='operator_released_unproven',
			hold_revision=hold_revision+1 WHERE hold_id=? AND hold_revision=? AND capacity_state='held'`, h.HoldID, h.Revision)
		if err := requireChanged(update, err, ErrConflict); err != nil {
			return err
		}
		op = processOperation{action: "release_hold", holdID: h.HoldID, principal: actor, intent: intent,
			generation: h.retirementGeneration, receipt: receipt}
		return op.insert(ctx, conn, p.OperationID, at)
	})
	if err != nil {
		return daemonproto.WorkerReleaseHoldResult{}, err
	}
	return result, nil
}

func (s *Store) resolveProcessHoldGrant(ctx context.Context, conn *sql.Conn, h retainedProcessHold) (Offer, error) {
	var id GrantIdentity
	err := conn.QueryRowContext(ctx, `SELECT run_id,attempt,generation,lease_token,worker_id,session_instance
		FROM pool_grants WHERE run_id=? AND generation=?`, h.RunID, h.retirementGeneration).
		Scan(&id.RunID, &id.Attempt, &id.Generation, &id.LeaseToken, &id.WorkerID, &id.SessionInstance)
	if errors.Is(err, sql.ErrNoRows) {
		return Offer{}, fmt.Errorf("%w: missing process hold grant", ErrConflict)
	}
	if err != nil {
		return Offer{}, err
	}
	ref := ExecutionRef{
		WorkerSession: WorkerSession{ProjectRoot: s.root, WorkerID: id.WorkerID, SessionInstance: id.SessionInstance},
		Binding:       h.binding,
	}
	offer, err := s.resolveExecution(ctx, conn, ref)
	if err != nil {
		return Offer{}, err
	}
	if id != offer.Grant.GrantIdentity || h.RowKey != offer.Run.RowKey ||
		h.Generation != h.retirementGeneration || h.WorkerID != id.WorkerID {
		return Offer{}, fmt.Errorf("%w: process hold grant identity changed", ErrConflict)
	}
	return offer, nil
}

func (s *Store) retireProcessHoldGrant(ctx context.Context, conn *sql.Conn, h retainedProcessHold, at time.Time) (string, error) {
	offer, err := s.resolveProcessHoldGrant(ctx, conn, h)
	if err != nil {
		return "", err
	}
	var others bool
	err = conn.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM pool_process_holds other JOIN pool_runs sibling ON sibling.row_key=other.run_row
		WHERE other.hold_id<>? AND other.capacity_state='held'
		AND (other.run_row=? OR sibling.task_ref=NULLIF(?,'')))`, h.HoldID, h.RowKey, h.TaskRef).Scan(&others)
	if err != nil {
		return "", err
	}
	stamp := timefmt.Format(at)
	id := offer.Grant.GrantIdentity
	result, err := conn.ExecContext(ctx, `UPDATE pool_grants AS g SET expires_at=MIN(expires_at,?),
		retired_at=COALESCE(retired_at,?) WHERE g.run_id=? AND g.attempt=? AND g.generation=?
		AND g.lease_token=? AND g.worker_id=? AND g.session_instance=?`, append([]any{stamp, stamp}, id.args()...)...)
	if err := requireChanged(result, err, ErrConflict); err != nil {
		return "", err
	}
	if others {
		return "still_held", nil
	}
	if offer.Run.Status != "leased" && offer.Run.Status != "pending" {
		return "not_runnable", nil
	}
	// A newer acquisition, if present, owns the run's status.
	result, err = conn.ExecContext(ctx, `UPDATE pool_runs SET status='pending' WHERE row_key=? AND status IN ('leased','pending')
		AND NOT EXISTS(SELECT 1 FROM pool_grants WHERE run_id=? AND generation>?)`, h.RowKey, id.RunID, id.Generation)
	if err := requireChanged(result, err, ErrConflict); err != nil {
		return "", err
	}
	return "requeued", nil
}

// recordLossHold keeps a lost acquisition's process hold in step with the loss
// report, inside the loss transaction. Entered work with unknown drain is held;
// a proven drain that retires the grant settles that hold as proof, never as an
// operator release. A no-engine-launch proof is refused once a launch exists.
// It runs on replays too: a proof deferred by an unresolved effect settles the
// hold when its identical report is retried, and both writes are idempotent.
func recordLossHold(ctx context.Context, conn *sql.Conn, offer Offer, drain executor.DrainEvidence, entered, retire bool, at string) error {
	if !drainProven(drain) {
		if entered && !retire {
			return insertProcessHold(ctx, conn, offer, &drain, at)
		}
		return nil
	}
	if drain.Reason == executor.DrainReasonNoEngineLaunch && len(drain.Evidence) == 0 {
		if err := verifyNoProcessLaunch(ctx, conn, offer); err != nil {
			return err
		}
	}
	if !retire {
		return nil
	}
	proof, err := json.Marshal(daemonproto.ProcessDrain{
		State: drain.State, Evidence: append([]execproc.ProcessEvidence{}, drain.Evidence...), Reason: drain.Reason,
	})
	if err != nil {
		return err
	}
	_, err = conn.ExecContext(ctx, `UPDATE pool_process_holds SET capacity_state='proven_drained',
		material_state='proven_drained',hold_revision=hold_revision+1,observed_at=?,process_drain_json=?
		WHERE run_row=? AND generation=? AND capacity_state='held'`,
		at, string(proof), offer.Run.RowKey, offer.Grant.Generation)
	return err
}
