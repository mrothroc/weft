package poolstore

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	"wefthq.dev/weft/core/timefmt"

	"wefthq.dev/weft/core/executor"
)

type ExecutionRef struct {
	WorkerSession
	Binding executor.LeaseBinding
}

type OperationRequest struct {
	RowKey     string
	Kind       string
	Key        string
	Execution  *ExecutionRef
	Payload    []byte
	AdmitUntil string `json:",omitempty"`
}

type OperationState string

const (
	OperationAbsent    OperationState = "absent"
	OperationPending   OperationState = "pending"
	OperationApplied   OperationState = "applied"
	OperationRefused   OperationState = "refused"
	OperationCancelled OperationState = "cancelled"
)

type OperationResult struct {
	State   OperationState
	Payload []byte
}

type OperationRecord struct {
	Request OperationRequest
	Digest  string
	Result  OperationResult
}

func (o Offer) ExecutionRef(root string) ExecutionRef {
	lease := executor.LeaseRef{Token: o.Run.RowKey, Generation: strconv.FormatInt(o.Grant.Generation, 10)}
	return ExecutionRef{
		WorkerSession: WorkerSession{ProjectRoot: root, WorkerID: o.Grant.WorkerID, SessionInstance: o.Grant.SessionInstance},
		Binding: executor.LeaseBinding{
			Run: executor.RunBinding{
				RunID: o.Run.RunID, ProviderAdmissionKey: o.Run.AdmissionKey, Attempt: o.Grant.Attempt,
				DispatchedAt: o.Run.DispatchedAt, Placement: o.Run.Placement, PredecessorRunID: o.Run.PredecessorRunID,
				Lease: lease,
			},
			TaskID: o.Run.TaskRef, ExecutionID: o.ExecutionID, Lease: lease,
		},
	}
}

// resolveExecution authenticates the worker-visible binding against the durable
// offer. Mutations must additionally check current authority under their writer.
func (s *Store) resolveExecution(ctx context.Context, reader runReader, ref ExecutionRef) (Offer, error) {
	if err := s.validateSession(ref.WorkerSession); err != nil {
		return Offer{}, err
	}
	run, err := readRun(ctx, reader, "row_key", ref.Binding.Lease.Token)
	if errors.Is(err, ErrNotFound) {
		return Offer{}, ErrStaleGrant
	}
	if err != nil {
		return Offer{}, err
	}
	var raw []byte
	var version int
	err = reader.QueryRowContext(ctx, `SELECT receipt,envelope_version FROM pool_operations
		WHERE run_row=? AND kind='offer' AND op_key=?`, run.RowKey, ref.Binding.Lease.Generation).Scan(&raw, &version)
	if errors.Is(err, sql.ErrNoRows) {
		return Offer{}, ErrStaleGrant
	}
	if err != nil {
		return Offer{}, err
	}
	var receipt offerReceipt
	if version != envelopeVersion || json.Unmarshal(raw, &receipt) != nil {
		return Offer{}, ErrUnavailable
	}
	offer := Offer{Run: run, Grant: receipt.Grant, ExecutionID: receipt.ExecutionID}
	expected := offer.ExecutionRef(s.root)
	if expected.WorkerSession != ref.WorkerSession || !expected.Binding.Equal(ref.Binding) ||
		receipt.Grant.RunID != run.RunID || !receipt.Grant.valid() || !validText(receipt.ExecutionID) {
		return Offer{}, ErrStaleGrant
	}
	return offer, nil
}

func (s *Store) BeginOperation(ctx context.Context, req OperationRequest) (OperationRecord, error) {
	return s.beginOperation(ctx, req, nil)
}

func (s *Store) beginOperation(ctx context.Context, req OperationRequest, check func(context.Context, *sql.Conn, Offer) error) (OperationRecord, error) {
	op, err := coordinatedOperation(req)
	if err != nil {
		return OperationRecord{}, err
	}
	var record OperationRecord
	err = s.immediate(ctx, func(ctx context.Context, conn *sql.Conn) error {
		record, err = inspectOperation(ctx, conn, op)
		if err != nil || record.Result.State != OperationAbsent {
			return err
		}
		at := timefmt.Format(s.now())
		var generation int64
		if req.Execution != nil {
			offer, err := s.resolveExecution(ctx, conn, *req.Execution)
			if err != nil {
				return err
			}
			if offer.Run.RowKey != req.RowKey {
				return ErrConflict
			}
			if err := requireLiveGrant(ctx, conn, offer.Grant.GrantIdentity, at); err != nil {
				return err
			}
			if check != nil {
				if err := check(ctx, conn, offer); err != nil {
					return err
				}
			}
			generation = offer.Grant.Generation
		} else {
			run, err := readRun(ctx, conn, "row_key", req.RowKey)
			if err != nil {
				return err
			}
			if run.Status != "pending" && run.Status != "provisional" {
				return ErrUnavailable
			}
		}
		if err := insertIntent(ctx, conn, req, op, generation, at); err != nil {
			return err
		}
		record = OperationRecord{Request: req, Digest: op.digest, Result: OperationResult{State: OperationPending}}
		return nil
	})
	if err != nil {
		return OperationRecord{}, err
	}
	return record, nil
}

func insertIntent(ctx context.Context, conn *sql.Conn, req OperationRequest, op operation, generation int64, at string) error {
	raw, err := json.Marshal(req)
	if err != nil {
		return err
	}
	result, err := conn.ExecContext(ctx, `INSERT INTO pool_operations
			(run_row,kind,op_key,generation,request_digest,envelope_version,intent,created_at)
			SELECT row_key,?,?,NULLIF(?,0),?,?,?,? FROM pool_runs WHERE row_key=?
			AND NOT EXISTS (SELECT 1 FROM pool_operations o JOIN pool_runs related ON related.row_key=o.run_row
				WHERE o.receipt IS NULL AND related.row_key<>pool_runs.row_key AND related.task_ref=pool_runs.task_ref)`,
		op.kind, op.key, generation, op.digest, envelopeVersion, raw, at, req.RowKey)
	return requireChanged(result, err, ErrUnavailable)
}

// A separate namespace protects acquisition and terminal receipts from effect
// operation keys supplied by the coordinator.
func coordinatedOperation(req OperationRequest) (operation, error) {
	if !validText(req.RowKey, req.Kind, req.Key) {
		return operation{}, ErrInvalid
	}
	if req.Execution != nil {
		ref := *req.Execution
		ref.Binding = ref.Binding.Canonical()
		req.Execution = &ref
	}
	return newOperation(req.RowKey, "effect/"+req.Kind, req.Key, req)
}

func (s *Store) InspectOperation(ctx context.Context, req OperationRequest) (OperationRecord, error) {
	op, err := coordinatedOperation(req)
	if err != nil {
		return OperationRecord{}, err
	}
	return inspectOperation(ctx, s.db, op)
}

func inspectOperation(ctx context.Context, reader runReader, op operation) (OperationRecord, error) {
	record, err := scanOperation(reader.QueryRowContext(ctx, `SELECT request_digest,envelope_version,intent,receipt
		FROM pool_operations WHERE run_row=? AND kind=? AND op_key=?`, op.rowKey, op.kind, op.key))
	if errors.Is(err, sql.ErrNoRows) {
		return OperationRecord{Result: OperationResult{State: OperationAbsent}}, nil
	}
	if err != nil {
		return OperationRecord{}, err
	}
	if record.Digest != op.digest {
		return OperationRecord{}, fmt.Errorf("%w: operation input changed", ErrConflict)
	}
	return record, nil
}

func scanOperation(row interface{ Scan(...any) error }) (OperationRecord, error) {
	var record OperationRecord
	var version int
	var intent, receipt []byte
	if err := row.Scan(&record.Digest, &version, &intent, &receipt); err != nil {
		return OperationRecord{}, err
	}
	if version != envelopeVersion || json.Unmarshal(intent, &record.Request) != nil {
		return OperationRecord{}, ErrUnavailable
	}
	op, err := coordinatedOperation(record.Request)
	if err != nil || op.digest != record.Digest {
		return OperationRecord{}, ErrUnavailable
	}
	if receipt == nil {
		record.Result.State = OperationPending
	} else if json.Unmarshal(receipt, &record.Result) != nil || !record.Result.settled() {
		return OperationRecord{}, ErrUnavailable
	}
	return record, nil
}

func (result OperationResult) settled() bool {
	return result.State == OperationApplied || result.State == OperationRefused || result.State == OperationCancelled
}

func (s *Store) SettleOperation(ctx context.Context, req OperationRequest, result OperationResult) (OperationRecord, error) {
	op, err := coordinatedOperation(req)
	if err != nil {
		return OperationRecord{}, err
	}
	var record OperationRecord
	err = s.immediate(ctx, func(ctx context.Context, conn *sql.Conn) error {
		record, err = settleOperation(ctx, conn, op, result, timefmt.Format(s.now()))
		return err
	})
	if err != nil {
		return OperationRecord{}, err
	}
	return record, nil
}

func settleOperation(ctx context.Context, conn *sql.Conn, op operation, result OperationResult, at string) (OperationRecord, error) {
	if !result.settled() {
		return OperationRecord{}, ErrInvalid
	}
	record, err := inspectOperation(ctx, conn, op)
	if err != nil {
		return OperationRecord{}, err
	}
	switch record.Result.State {
	case OperationAbsent:
		return OperationRecord{}, ErrNotFound
	case OperationPending:
		raw, err := json.Marshal(result)
		if err != nil {
			return OperationRecord{}, err
		}
		update, err := conn.ExecContext(ctx, `UPDATE pool_operations SET receipt=?,settled_at=?
			WHERE run_row=? AND kind=? AND op_key=? AND request_digest=? AND receipt IS NULL`,
			raw, at, op.rowKey, op.kind, op.key, op.digest)
		if err := requireChanged(update, err, ErrConflict); err != nil {
			return OperationRecord{}, err
		}
		record.Result = result
	default:
		if record.Result.State != result.State || (record.Result.Payload == nil) != (result.Payload == nil) ||
			!bytes.Equal(record.Result.Payload, result.Payload) {
			return OperationRecord{}, ErrConflict
		}
	}
	return record, nil
}

func (s *Store) ListUnsettled(ctx context.Context) ([]OperationRecord, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT request_digest,envelope_version,intent,receipt
		FROM pool_operations WHERE kind GLOB 'effect/*' AND receipt IS NULL ORDER BY created_at,run_row,kind,op_key`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	records := make([]OperationRecord, 0)
	for rows.Next() {
		record, err := scanOperation(rows)
		if err != nil {
			return nil, err
		}
		records = append(records, record)
	}
	return records, rows.Err()
}

// Authority reads the durable issuer identity and epoch as a single snapshot.
func (s *Store) Authority(ctx context.Context) (id string, epoch int64, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT a.value,e.value FROM _pool_meta a,_pool_meta e
		WHERE a.key='authority_id' AND e.key='authority_epoch'`).Scan(&id, &epoch)
	return
}

func (s *Store) ResolveExecution(ctx context.Context, ref ExecutionRef) (Offer, error) {
	return s.resolveExecution(ctx, s.db, ref)
}

func (s *Store) EffectAt(ctx context.Context, row, key string) (OperationRecord, error) {
	record, err := scanOperation(s.db.QueryRowContext(ctx, `SELECT request_digest,envelope_version,intent,receipt
		FROM pool_operations WHERE run_row=? AND op_key=? AND kind GLOB 'effect/*'`, row, key))
	if errors.Is(err, sql.ErrNoRows) {
		return OperationRecord{Result: OperationResult{State: OperationAbsent}}, nil
	}
	return record, err
}

// BeginExecutionEffect serializes predecessor proof and entry prerequisites
// with admission of the intent that fences the grant.
func (s *Store) BeginExecutionEffect(ctx context.Context, req OperationRequest, predecessor int64, mustBeEntered bool) (OperationRecord, error) {
	return s.beginOperation(ctx, req, func(ctx context.Context, conn *sql.Conn, offer Offer) error {
		if err := requireNoPendingEffect(ctx, conn, offer.Run.RowKey); err != nil {
			return err
		}
		_, entered, err := grantEntry(ctx, conn, offer)
		if err != nil {
			return err
		}
		if mustBeEntered && !entered {
			return ErrConflict
		}
		if predecessor == 0 {
			return nil
		}
		var safe bool
		err = conn.QueryRowContext(ctx, `SELECT EXISTS(
			SELECT 1 FROM pool_grants g WHERE g.run_id=? AND g.generation=? AND g.retired_at IS NOT NULL
			AND (NOT EXISTS(SELECT 1 FROM pool_operations WHERE run_row=? AND generation=g.generation
				AND kind IN ('ack','terminal-hold'))
				OR EXISTS(SELECT 1 FROM pool_operations WHERE run_row=? AND generation=g.generation
				AND kind='lease-drained')))`, offer.Run.RunID, predecessor, offer.Run.RowKey, offer.Run.RowKey).Scan(&safe)
		if err == nil && (!safe || predecessor >= offer.Grant.Generation) {
			err = ErrConflict
		}
		return err
	})
}

func (s *Store) WithLiveExecution(ctx context.Context, ref ExecutionRef, apply func(context.Context, *sql.Conn) error) error {
	return s.immediate(ctx, func(ctx context.Context, conn *sql.Conn) error {
		offer, err := s.resolveExecution(ctx, conn, ref)
		if err != nil {
			return err
		}
		if err := requireLiveGrant(ctx, conn, offer.Grant.GrantIdentity, timefmt.Format(s.now())); err != nil {
			return err
		}
		return apply(ctx, conn)
	})
}

func (s *Store) CurrentGrant(ctx context.Context, runID string) (Grant, error) {
	var generation int64
	err := s.db.QueryRowContext(ctx, `SELECT generation FROM pool_grants WHERE run_id=? AND retired_at IS NULL`, runID).Scan(&generation)
	if errors.Is(err, sql.ErrNoRows) {
		return Grant{}, ErrNotFound
	}
	if err != nil {
		return Grant{}, err
	}
	return s.GetGrant(ctx, runID, generation)
}

// SettleExecutionEffect commits the plugin receipt with the corresponding core
// entry or terminal marker. A committed intent fences regrant across expiry.
func (s *Store) SettleExecutionEffect(ctx context.Context, req OperationRequest, result OperationResult, ack bool, terminal *TerminalRequest, release *OperationRequest) (TerminalReceipt, error) {
	op, err := coordinatedOperation(req)
	if err != nil {
		return TerminalReceipt{}, err
	}
	var out TerminalReceipt
	err = s.immediate(ctx, func(ctx context.Context, conn *sql.Conn) error {
		at := timefmt.Format(s.now())
		if _, err := settleOperation(ctx, conn, op, result, at); err != nil {
			return err
		}
		if result.State != OperationApplied {
			return nil
		}
		if terminal != nil {
			var err error
			out, err = s.settleTerminalOn(ctx, conn, *terminal, true)
			if err != nil || out.CapacityHeld || release == nil {
				return err
			}
			return stageRelease(ctx, conn, *release, out.Generation, at)
		}
		if !ack {
			return nil
		}
		offer, err := s.resolveExecution(ctx, conn, *req.Execution)
		if err != nil {
			return err
		}
		marker, err := grantOperation(offer, "ack", offer.ExecutionID)
		if err != nil {
			return err
		}
		if _, found, err := loadReceipt[bool](ctx, conn, marker); err != nil || found {
			return err
		}
		current, _, err := grantEntry(ctx, conn, offer)
		if err != nil {
			return err
		}
		if !current {
			return ErrStaleGrant
		}
		return marker.settle(ctx, conn, offer.Grant.Generation, at, true)
	})
	return out, err
}

func stageRelease(ctx context.Context, conn *sql.Conn, req OperationRequest, generation int64, at string) error {
	op, err := coordinatedOperation(req)
	if err != nil {
		return err
	}
	prior, err := inspectOperation(ctx, conn, op)
	if err != nil || prior.Result.State != OperationAbsent {
		return err
	}
	return insertIntent(ctx, conn, req, op, generation, at)
}

func (s *Store) StagePreEntryRelease(ctx context.Context, lock OperationRequest, outcome OperationResult, release OperationRequest) error {
	return s.immediate(ctx, func(ctx context.Context, conn *sql.Conn) error {
		offer, err := s.resolveExecution(ctx, conn, *release.Execution)
		if err != nil {
			return err
		}
		current, entered, err := grantEntry(ctx, conn, offer)
		if err != nil {
			return err
		}
		if !current || entered {
			return ErrStaleGrant
		}
		at := timefmt.Format(s.now())
		op, err := coordinatedOperation(lock)
		if err != nil {
			return err
		}
		if _, err := settleOperation(ctx, conn, op, outcome, at); err != nil {
			return err
		}
		if err := requireNoPendingEffect(ctx, conn, offer.Run.RowKey); err != nil {
			return err
		}
		return stageRelease(ctx, conn, release, offer.Grant.Generation, at)
	})
}

func (s *Store) SettlePreEntryRelease(ctx context.Context, req OperationRequest, result OperationResult) error {
	return s.immediate(ctx, func(ctx context.Context, conn *sql.Conn) error {
		op, err := coordinatedOperation(req)
		if err != nil {
			return err
		}
		at := timefmt.Format(s.now())
		prior, err := inspectOperation(ctx, conn, op)
		if err != nil {
			return err
		}
		if _, err := settleOperation(ctx, conn, op, result, at); err != nil {
			return err
		}
		if prior.Result.State == OperationApplied {
			return nil
		}
		offer, err := s.resolveExecution(ctx, conn, *req.Execution)
		if err != nil {
			return err
		}
		current, entered, err := grantEntry(ctx, conn, offer)
		if err != nil {
			return err
		}
		if !current || entered {
			return ErrStaleGrant
		}
		return expireExecution(ctx, conn, offer, at, true)
	})
}

// LatestWorkerPulse reads the last pulse for an open session in this project.
func (s *Store) LatestWorkerPulse(ctx context.Context) (worker, stamp string, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT worker_id,last_seen FROM pool_workers w
		WHERE project_root=? AND session_instance IS NOT NULL AND COALESCE(admission,'open')='open'
		AND NOT EXISTS(SELECT 1 FROM pool_operations o WHERE o.run_row=w.row_key AND o.kind='worker-close')
		ORDER BY last_seen DESC,worker_id LIMIT 1`, s.root).Scan(&worker, &stamp)
	return
}
