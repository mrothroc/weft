package poolstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"
)

func processRecoveryDigest(v any) (string, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return daemonproto.DispatchRequestDigest(raw)
}
func normalizeRecoveryEvidence(e execproc.ProcessEvidence) execproc.ProcessEvidence {
	if e.Owned != nil {
		e.Owned = append([]execproc.ProcessIdentity{}, e.Owned...)
	}
	sort.Slice(e.Owned, func(i, j int) bool {
		if e.Owned[i].PID != e.Owned[j].PID {
			return e.Owned[i].PID < e.Owned[j].PID
		}
		return e.Owned[i].Birth < e.Owned[j].Birth
	})
	return e
}
func processRecoveryRecordDigest(r daemonproto.ProcessRecoveryRecord) (string, error) {
	r.Launches = append([]daemonproto.ProcessLaunchRecord{}, r.Launches...)
	for i, l := range r.Launches {
		if l.Evidence != nil {
			e := normalizeRecoveryEvidence(*l.Evidence)
			r.Launches[i].Evidence = &e
		}
	}
	sort.Slice(r.Launches, func(i, j int) bool { return r.Launches[i].Nonce < r.Launches[j].Nonce })
	return processRecoveryDigest(struct {
		Version  int                               `json:"version"`
		Host     daemonproto.ProcessHostIdentity   `json:"host"`
		Launches []daemonproto.ProcessLaunchRecord `json:"launches"`
	}{r.Version, r.Host, r.Launches})
}
func processRecoveryProofDigest(d daemonproto.ProcessDrain) (string, error) {
	d.Evidence = append([]execproc.ProcessEvidence{}, d.Evidence...)
	for i, e := range d.Evidence {
		d.Evidence[i] = normalizeRecoveryEvidence(e)
	}
	sort.Slice(d.Evidence, func(i, j int) bool { return d.Evidence[i].Nonce < d.Evidence[j].Nonce })
	return processRecoveryDigest(d)
}
func recoveryEligible(r daemonproto.ProcessRecoveryRecord) bool {
	if len(r.Launches) == 0 {
		return false
	}
	for _, l := range r.Launches {
		if l.Phase != "finished" || l.Evidence == nil || !l.Evidence.Joined && !l.Evidence.NotStarted || l.Uncertainty != "none" && l.Uncertainty != "snapshot_unavailable" {
			return false
		}
	}
	return true
}

// processIdentityKey identifies a retained process by PID and birth identity.
// Core's recovery code compares retained identities the same way: PID-keyed
// lookups whose value's Birth must still match. Zombie is process state, not
// identity, so a process that merely became a zombie is not a replacement.
type processIdentityKey struct {
	pid   int
	birth string
}

func recoveryTransition(old, next daemonproto.ProcessRecoveryRecord) bool {
	if old.Version != next.Version || old.Host != next.Host || len(old.Launches) != len(next.Launches) {
		return false
	}
	byNonce := map[string]daemonproto.ProcessLaunchRecord{}
	for _, l := range next.Launches {
		byNonce[l.Nonce] = l
	}
	for _, l := range old.Launches {
		n, ok := byNonce[l.Nonce]
		if !ok || n.Phase != "finished" || n.Evidence == nil || l.Evidence == nil || l.OutageCount == nil || n.OutageCount == nil || *n.OutageCount < *l.OutageCount || l.Uncertainty == "sticky" && n.Uncertainty != "sticky" {
			return false
		}
		a, b := l.Evidence, n.Evidence
		if a.Nonce != b.Nonce || a.Joined != b.Joined || a.NotStarted != b.NotStarted || a.Leader != b.Leader || !reflect.DeepEqual(a.InitialSample, b.InitialSample) || !reflect.DeepEqual(a.PostJoinSample, b.PostJoinSample) {
			return false
		}
		original := map[processIdentityKey]bool{}
		for _, id := range a.Owned {
			original[processIdentityKey{id.PID, id.Birth}] = true
			found := false
			for _, retained := range b.Owned {
				if retained == id {
					found = true
				}
			}
			if !found && !b.DrainKnown {
				return false
			}
		}
		for _, id := range b.Owned {
			if !original[processIdentityKey{id.PID, id.Birth}] {
				return false
			}
		}
		if !b.DrainKnown && !reflect.DeepEqual(a.Owned, b.Owned) {
			return false
		}
	}
	return true
}

// processRecoveryRecord reads the latest finished census, or derives the
// frozen inventory from the last recorded phase of each launch.
func processRecoveryRecord(ctx context.Context, conn *sql.Conn, h retainedProcessHold) (daemonproto.ProcessRecoveryRecord, error) {
	var raw []byte
	err := conn.QueryRowContext(ctx, `SELECT receipt_json FROM pool_process_recovery_operations
		WHERE hold_id=? AND action='finish_census' ORDER BY rowid DESC LIMIT 1`, h.HoldID).Scan(&raw)
	if err == nil {
		receipt, err := daemonproto.DecodeWorkerProcessRecoveryApplyResult(raw)
		if err != nil {
			return daemonproto.ProcessRecoveryRecord{}, err
		}
		if receipt.Action != "finish_census" || receipt.HoldID != h.HoldID {
			return daemonproto.ProcessRecoveryRecord{}, ErrConflict
		}
		return *receipt.Observation, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return daemonproto.ProcessRecoveryRecord{}, err
	}
	host, found, err := firstProcessHost(ctx, conn, h.RowKey, h.Generation)
	if err != nil {
		return daemonproto.ProcessRecoveryRecord{}, err
	}
	if !found {
		return daemonproto.ProcessRecoveryRecord{}, fmt.Errorf("%w: process hold has no recorded launches", ErrConflict)
	}
	rows, err := conn.QueryContext(ctx, `SELECT l.record_json FROM pool_process_launches l
		WHERE l.run_row=? AND l.generation=? AND NOT EXISTS (
			SELECT 1 FROM pool_process_launches newer WHERE newer.run_row=l.run_row
			AND newer.generation=l.generation AND newer.nonce=l.nonce AND newer.rowid>l.rowid)
		ORDER BY l.nonce`, h.RowKey, h.Generation)
	if err != nil {
		return daemonproto.ProcessRecoveryRecord{}, err
	}
	defer func() { _ = rows.Close() }()
	record := daemonproto.ProcessRecoveryRecord{Version: daemonproto.ProcessDrainRecoveryVersion, Host: host}
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return daemonproto.ProcessRecoveryRecord{}, err
		}
		launch, err := daemonproto.DecodeProcessLaunchRecord(raw)
		if err != nil {
			return daemonproto.ProcessRecoveryRecord{}, err
		}
		record.Launches = append(record.Launches, launch)
	}
	if err := rows.Err(); err != nil {
		return daemonproto.ProcessRecoveryRecord{}, err
	}
	record.Digest, err = processRecoveryRecordDigest(record)
	return record, err
}

func pendingProcessCensus(ctx context.Context, conn *sql.Conn, holdID string) (processOperation, error) {
	var op processOperation
	err := conn.QueryRowContext(ctx, `SELECT b.principal,b.generation_fence,b.receipt_json
		FROM pool_process_recovery_operations b WHERE b.hold_id=? AND b.action='begin_census'
		AND NOT EXISTS(SELECT 1 FROM pool_process_recovery_operations f WHERE f.hold_id=b.hold_id
			AND f.action='finish_census' AND json_extract(f.receipt_json,'$.census_id')=b.operation_id)`,
		holdID).Scan(&op.principal, &op.generation, &op.receipt)
	return op, err
}

// ApplyProcessRecovery fences one census or retrieves its immutable receipt.
func (s *Store) ApplyProcessRecovery(ctx context.Context, p daemonproto.WorkerProcessRecoveryApplyParams, principal string) (daemonproto.WorkerProcessRecoveryApplyResult, error) {
	var result daemonproto.WorkerProcessRecoveryApplyResult
	raw, err := json.Marshal(p)
	if err != nil {
		return result, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	p, err = daemonproto.DecodeWorkerProcessRecoveryApplyParams(raw)
	if err != nil {
		return result, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if strings.TrimSpace(principal) == "" {
		return result, fmt.Errorf("%w: process recovery requires an authenticated principal", ErrInvalid)
	}
	logical := p
	logical.Observation, logical.Drain = nil, nil
	intent, err := processRecoveryDigest(struct {
		Method    string
		Params    daemonproto.WorkerProcessRecoveryApplyParams
		Principal string
	}{daemonproto.MethodWorkerProcessRecoveryApply, logical, principal})
	if err != nil {
		return result, err
	}
	err = s.immediate(ctx, func(ctx context.Context, conn *sql.Conn) error {
		op, err := readProcessOperation(ctx, conn, p.OperationID)
		switch {
		case err == nil:
			result, err = replayProcessRecovery(ctx, conn, p, op, intent, principal)
		case !errors.Is(err, sql.ErrNoRows):
			return err
		case p.Action == "read_receipt":
			return ErrProcessRecoveryReceiptNotFound
		default:
			result, err = s.applyProcessCensus(ctx, conn, p, principal, intent)
		}
		return err
	})
	if err != nil {
		return daemonproto.WorkerProcessRecoveryApplyResult{}, err
	}
	return result, nil
}

func replayProcessRecovery(ctx context.Context, conn *sql.Conn, p daemonproto.WorkerProcessRecoveryApplyParams,
	op processOperation, intent, principal string) (daemonproto.WorkerProcessRecoveryApplyResult, error) {
	var zero daemonproto.WorkerProcessRecoveryApplyResult
	if op.action == "release_hold" || op.principal != principal || op.holdID != p.HoldID {
		return zero, fmt.Errorf("%w: operation ID has a different process intent", ErrConflict)
	}
	receipt, err := daemonproto.DecodeWorkerProcessRecoveryApplyResult(op.receipt)
	if err != nil {
		return zero, err
	}
	if receipt.ExpectedHoldRevision != p.ExpectedHoldRevision || receipt.OperationID != p.OperationID ||
		receipt.HoldID != p.HoldID || receipt.Action != op.action {
		return zero, ErrConflict
	}
	var host daemonproto.ProcessHostIdentity
	if receipt.Observation != nil {
		host = receipt.Observation.Host
	} else {
		// The first pending launch is immutable across later censuses and release.
		var found bool
		var row string
		err = conn.QueryRowContext(ctx, `SELECT run_row FROM pool_process_holds WHERE hold_id=? AND generation=?`,
			op.holdID, op.generation).Scan(&row)
		if err != nil {
			return zero, err
		}
		host, found, err = firstProcessHost(ctx, conn, row, op.generation)
		if err != nil {
			return zero, err
		}
		if !found {
			return zero, ErrConflict
		}
	}
	if host.DerivationVersion != p.Host.DerivationVersion {
		return zero, ErrProcessRecoveryOriginUnverifiable
	}
	if p.Action != "read_receipt" && op.intent != intent {
		return zero, fmt.Errorf("%w: operation ID has a different process intent", ErrConflict)
	}
	if host != p.Host {
		return zero, ErrProcessRecoveryOriginMismatch
	}
	receipt.Replayed = true
	return receipt, nil
}

func (s *Store) applyProcessCensus(ctx context.Context, conn *sql.Conn, p daemonproto.WorkerProcessRecoveryApplyParams,
	principal, intent string) (daemonproto.WorkerProcessRecoveryApplyResult, error) {
	var zero daemonproto.WorkerProcessRecoveryApplyResult
	h, err := readProcessHold(ctx, conn, p.HoldID)
	if errors.Is(err, ErrNotFound) {
		return zero, ErrConflict
	}
	if err != nil {
		return zero, err
	}
	if h.CapacityState != "held" || h.Revision != p.ExpectedHoldRevision {
		return zero, fmt.Errorf("%w: process hold revision or capacity changed", ErrConflict)
	}
	record, err := processRecoveryRecord(ctx, conn, h)
	if err != nil {
		return zero, err
	}
	if record.Host.DerivationVersion != p.Host.DerivationVersion {
		return zero, ErrProcessRecoveryOriginUnverifiable
	}
	if record.Digest != p.RecoveryDigest || !recoveryEligible(record) {
		return zero, fmt.Errorf("%w: recovery inventory changed or lacks eligible evidence", ErrConflict)
	}
	if record.Host != p.Host {
		return zero, ErrProcessRecoveryOriginMismatch
	}
	if _, err := s.resolveProcessHoldGrant(ctx, conn, h); err != nil {
		return zero, err
	}
	pending, err := pendingProcessCensus(ctx, conn, h.HoldID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return zero, err
	}
	at := s.now().UTC()
	receipt := daemonproto.WorkerProcessRecoveryApplyResult{
		Action: p.Action, OperationID: p.OperationID, HoldID: p.HoldID,
		ExpectedHoldRevision: h.Revision, ResultingHoldRevision: h.Revision + 1,
		RecoveryDigest: record.Digest, State: "held_unknown", RecordedAt: at, QueueEffect: "still_held",
	}
	switch p.Action {
	case "begin_census":
		if err == nil {
			return zero, fmt.Errorf("%w: process census already pending", ErrConflict)
		}
		receipt.CensusID = p.OperationID
	case "finish_census":
		if p.Observation == nil || p.Drain == nil {
			return zero, fmt.Errorf("%w: a census finish carries its observation and drain", ErrInvalid)
		}
		if err != nil || pending.principal != principal || pending.generation != h.retirementGeneration {
			return zero, fmt.Errorf("%w: no pending census for this principal and generation", ErrConflict)
		}
		begin, err := daemonproto.DecodeWorkerProcessRecoveryApplyResult(pending.receipt)
		if err != nil || begin.Action != "begin_census" || begin.HoldID != h.HoldID || begin.CensusID != p.CensusID ||
			begin.ResultingHoldRevision != h.Revision || begin.RecoveryDigest != record.Digest || !recoveryTransition(record, *p.Observation) {
			return zero, fmt.Errorf("%w: census does not extend its retained process evidence", ErrConflict)
		}
		receipt.CensusID, receipt.Observation, receipt.Drain = p.CensusID, p.Observation, p.Drain
		receipt.ProofDigest, err = processRecoveryProofDigest(*p.Drain)
		if err != nil {
			return zero, err
		}
		if p.Drain.State == "proven_drained" {
			receipt.State = "proven_drained"
			receipt.QueueEffect, err = s.retireProcessHoldGrant(ctx, conn, h, at)
			if err != nil {
				return zero, err
			}
		}
	}

	if err := advanceProcessCensusHold(ctx, conn, h, receipt); err != nil {
		return zero, err
	}
	raw, err := json.Marshal(receipt)
	if err != nil {
		return zero, err
	}
	if _, err := daemonproto.DecodeWorkerProcessRecoveryApplyResult(raw); err != nil {
		return zero, err
	}
	op := processOperation{action: p.Action, holdID: h.HoldID, principal: principal, intent: intent,
		generation: h.retirementGeneration, receipt: raw}
	return receipt, op.insert(ctx, conn, p.OperationID, at)
}

func advanceProcessCensusHold(ctx context.Context, conn *sql.Conn, h retainedProcessHold, receipt daemonproto.WorkerProcessRecoveryApplyResult) error {
	if receipt.State == "proven_drained" {
		proof, err := json.Marshal(receipt.Drain)
		if err != nil {
			return err
		}
		result, err := conn.ExecContext(ctx, `UPDATE pool_process_holds SET hold_revision=hold_revision+1,
			capacity_state='proven_drained',material_state='proven_drained',observed_at=?,process_drain_json=?
			WHERE hold_id=? AND hold_revision=? AND capacity_state='held'`,
			timefmt.Format(receipt.RecordedAt), string(proof), h.HoldID, h.Revision)
		return requireChanged(result, err, ErrConflict)
	}
	result, err := conn.ExecContext(ctx, `UPDATE pool_process_holds SET hold_revision=hold_revision+1
		WHERE hold_id=? AND hold_revision=? AND capacity_state='held'`, h.HoldID, h.Revision)
	return requireChanged(result, err, ErrConflict)
}
