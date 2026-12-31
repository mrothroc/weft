package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"sort"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func processRecoveryDigest(v any) (string, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return public.DispatchRequestDigest(raw)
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
func processRecoveryRecordDigest(r public.ProcessRecoveryRecord) (string, error) {
	r.Launches = append([]public.ProcessLaunchRecord{}, r.Launches...)
	for i, l := range r.Launches {
		if l.Evidence != nil {
			e := normalizeRecoveryEvidence(*l.Evidence)
			r.Launches[i].Evidence = &e
		}
	}
	sort.Slice(r.Launches, func(i, j int) bool { return r.Launches[i].Nonce < r.Launches[j].Nonce })
	return processRecoveryDigest(struct {
		Version  int                          `json:"version"`
		Host     public.ProcessHostIdentity   `json:"host"`
		Launches []public.ProcessLaunchRecord `json:"launches"`
	}{r.Version, r.Host, r.Launches})
}
func processRecoveryProofDigest(d public.ProcessDrain) (string, error) {
	d.Evidence = append([]execproc.ProcessEvidence{}, d.Evidence...)
	for i, e := range d.Evidence {
		d.Evidence[i] = normalizeRecoveryEvidence(e)
	}
	sort.Slice(d.Evidence, func(i, j int) bool { return d.Evidence[i].Nonce < d.Evidence[j].Nonce })
	return processRecoveryDigest(d)
}
func processRecoverySelection(ctx context.Context, q querier, id string, generation int64) (public.ProcessHostIdentity, error) {
	var host public.ProcessHostIdentity
	var version int
	var raw sql.NullString
	if err := q.QueryRowContext(ctx, "SELECT process_drain_version,process_host_json FROM task_queue WHERE id=? AND lease_generation=?", id, generation).Scan(&version, &raw); err != nil {
		return host, storage.ErrProcessHoldFence
	}
	if version != 1 || !raw.Valid {
		return host, storage.ErrProcessHoldConflict
	}
	decoded, err := public.DecodeProcessHostIdentity([]byte(raw.String))
	if err != nil {
		return host, storage.ErrProcessHoldConflict
	}
	return decoded, nil
}

// VerifyNoProcessLaunch checks the captured recovery grant under the terminal
// mutation's reserved writer, which also serializes launch recording.
func (l *SQLiteTaskLeaser) VerifyNoProcessLaunch(ctx context.Context, store storage.Store, ref executor.LeaseRef) error {
	t, native := store.(*txStore)
	scope, reserved := ctx.Value(leaseTransactionKey{}).(leaseTransaction)
	binding, bound := executor.LeaseBindingFromContext(ctx)
	if !native || !reserved || scope.tx != t.tx || !bound || binding.Lease != ref {
		return storage.ErrProcessHoldFence
	}
	generation, err := parseLeaseGeneration(ref)
	if err != nil {
		return err
	}
	if _, err := processRecoverySelection(ctx, t.tx, ref.Token, generation); err != nil {
		return err
	}
	var recorded bool
	if err := t.tx.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM worker_process_launches WHERE queue_id=? AND lease_generation=?
	)`, ref.Token, generation).Scan(&recorded); err != nil {
		return err
	}
	if recorded {
		return storage.ErrProcessHoldConflict
	}
	return nil
}

func (t *txStore) RecordProcessLaunch(ctx context.Context, p public.WorkerProcessRecordParams, queue, worker, root string, at time.Time) (public.WorkerProcessRecordResult, error) {
	var result public.WorkerProcessRecordResult
	raw, err := json.Marshal(p)
	if err != nil {
		return result, err
	}
	p, err = public.DecodeWorkerProcessRecordParams(raw)
	if err != nil {
		return result, storage.ErrProcessHoldConflict
	}
	binding, ok := executor.LeaseBindingFromContext(ctx)
	if !ok || !binding.Equal(p.Binding) || at.IsZero() {
		return result, storage.ErrProcessHoldFence
	}
	if err = reserveLeaseWriter(ctx, t.tx); err != nil {
		return result, err
	}
	generation, err := positiveProcessGeneration(p.Binding.Lease.Generation)
	if err != nil {
		return result, err
	}
	replayOnly := queue == ""
	if replayOnly {
		if err = t.tx.QueryRowContext(ctx, "SELECT queue_id FROM worker_process_holds WHERE lease_token=? AND lease_generation=? AND execution_id=? AND worker_id=? AND registered_root=?", p.Binding.Lease.Token, generation, p.Binding.ExecutionID, worker, root).Scan(&queue); err != nil {
			return result, storage.ErrProcessHoldFence
		}
	}
	digest, err := public.DispatchRequestDigest(raw)
	if err != nil {
		return result, err
	}
	result = public.WorkerProcessRecordResult{Nonce: p.Record.Nonce, Phase: p.Record.Phase, PayloadDigest: digest}
	var old string
	err = t.tx.QueryRowContext(ctx, "SELECT payload_digest FROM worker_process_launches WHERE queue_id=? AND lease_generation=? AND nonce=? AND phase=?", queue, generation, p.Record.Nonce, p.Record.Phase).Scan(&old)
	if err == nil {
		if old != digest {
			return result, storage.ErrProcessHoldConflict
		}
		result.Replayed = true
		return result, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return result, err
	}
	if replayOnly {
		return result, storage.ErrProcessHoldConflict
	}
	g, err := readProcessHoldGrant(ctx, t.tx, queue)
	if errors.Is(err, sql.ErrNoRows) {
		return result, storage.ErrProcessHoldFence
	}
	if err != nil {
		return result, err
	}
	queueRoot := storage.CanonicalQueueRoot(root)
	if g.task != p.Binding.TaskID || g.run != p.Binding.Run.RunID || g.attempt != p.Binding.Run.Attempt || g.generation != generation || g.worker != worker || !storage.LeaseRootAdmits(queueRoot, storage.QueueSessionRoot(queueRoot, g.root)) || !g.required {
		return result, storage.ErrProcessHoldFence
	}
	host, err := processRecoverySelection(ctx, t.tx, queue, generation)
	if err != nil {
		return result, err
	}
	if host.DerivationVersion != p.Host.DerivationVersion {
		return result, storage.ErrProcessRecoveryOriginUnverifiable
	}
	if host != p.Host {
		return result, storage.ErrProcessRecoveryOriginMismatch
	}
	var frozen int
	if err = t.tx.QueryRowContext(ctx, "SELECT count(*) FROM worker_process_holds WHERE queue_id=? AND lease_generation=?", queue, generation).Scan(&frozen); err != nil {
		return result, err
	}
	if frozen != 0 {
		return result, storage.ErrProcessHoldConflict
	}
	var pending, finished int
	if err = t.tx.QueryRowContext(ctx, "SELECT count(*) FILTER(WHERE phase='launch_pending'),count(*) FILTER(WHERE phase='finished') FROM worker_process_launches WHERE queue_id=? AND lease_generation=? AND nonce=?", queue, generation, p.Record.Nonce).Scan(&pending, &finished); err != nil {
		return result, err
	}
	if finished != 0 || p.Record.Phase == "launch_pending" && (pending != 0 || g.status != "leased") || p.Record.Phase != "launch_pending" && pending != 1 {
		return result, storage.ErrProcessHoldConflict
	}
	if p.Record.Phase == "launch_pending" {
		var active bool
		if err = t.tx.QueryRowContext(ctx, "SELECT lease_expires_at IS NOT NULL AND "+normalizedQueueExpiry("lease_expires_at")+">? FROM task_queue WHERE id=?", formatTime(at), queue).Scan(&active); err != nil {
			return result, err
		}
		if !active {
			return result, storage.ErrProcessHoldFence
		}
	}
	// All phases for a nonce retain the exact original binding and native origin.
	if p.Record.Phase != "launch_pending" {
		var priorBinding, priorHost []byte
		if err = t.tx.QueryRowContext(ctx, "SELECT binding_json,host_json FROM worker_process_launches WHERE queue_id=? AND lease_generation=? AND nonce=? AND phase='launch_pending'", queue, generation, p.Record.Nonce).Scan(&priorBinding, &priorHost); err != nil {
			return result, err
		}
		var b executor.LeaseBinding
		h, err := public.DecodeProcessHostIdentity(priorHost)
		if err != nil || json.Unmarshal(priorBinding, &b) != nil || !b.Equal(p.Binding) {
			return result, storage.ErrProcessHoldConflict
		}
		if h.DerivationVersion != p.Host.DerivationVersion {
			return result, storage.ErrProcessRecoveryOriginUnverifiable
		}
		if h != p.Host {
			return result, storage.ErrProcessHoldConflict
		}
	}
	if p.Record.Phase == "finished" {
		var running []byte
		err = t.tx.QueryRowContext(ctx, "SELECT record_json FROM worker_process_launches WHERE queue_id=? AND lease_generation=? AND nonce=? AND phase='running'", queue, generation, p.Record.Nonce).Scan(&running)
		if err == nil {
			prior, e := public.DecodeProcessLaunchRecord(running)
			if e != nil || prior.Evidence == nil || p.Record.Evidence == nil || prior.Evidence.Leader != p.Record.Evidence.Leader {
				return result, storage.ErrProcessHoldConflict
			}
		} else if !errors.Is(err, sql.ErrNoRows) {
			return result, err
		}
	}
	b, _ := json.Marshal(p.Binding)
	h, _ := json.Marshal(p.Host)
	r, _ := json.Marshal(p.Record)
	_, err = t.tx.ExecContext(ctx, "INSERT INTO worker_process_launches(queue_id,lease_generation,nonce,phase,binding_json,host_json,record_json,payload_digest,recorded_at) VALUES(?,?,?,?,?,?,?,?,?)", queue, generation, p.Record.Nonce, p.Record.Phase, b, string(h), string(r), digest, formatTime(at))
	return result, err
}

func freezeProcessRecoveryInventory(ctx context.Context, tx *sql.Tx, id, queue string, generation int64) error {
	host, err := processRecoverySelection(ctx, tx, queue, generation)
	if errors.Is(err, storage.ErrProcessHoldConflict) {
		return nil
	}
	if err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, "SELECT nonce,record_json FROM worker_process_launches WHERE queue_id=? AND lease_generation=? ORDER BY nonce,CASE phase WHEN 'launch_pending' THEN 0 WHEN 'running' THEN 1 ELSE 2 END", queue, generation)
	if err != nil {
		return err
	}
	launches := map[string]public.ProcessLaunchRecord{}
	for rows.Next() {
		var nonce string
		var raw []byte
		if err = rows.Scan(&nonce, &raw); err != nil {
			_ = rows.Close()
			return err
		}
		record, e := public.DecodeProcessLaunchRecord(raw)
		if e != nil {
			_ = rows.Close()
			return e
		}
		launches[nonce] = record
	}
	err = rows.Err()
	closeErr := rows.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if len(launches) == 0 {
		return nil
	}
	record := public.ProcessRecoveryRecord{Version: 1, Host: host, Launches: make([]public.ProcessLaunchRecord, 0, len(launches))}
	for _, l := range launches {
		record.Launches = append(record.Launches, l)
	}
	sort.Slice(record.Launches, func(i, j int) bool { return record.Launches[i].Nonce < record.Launches[j].Nonce })
	record.Digest, err = processRecoveryRecordDigest(record)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(record)
	if err != nil {
		return err
	}
	if _, err = public.DecodeProcessRecoveryRecord(raw); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "UPDATE worker_process_holds SET recovery_record_json=?,recovery_digest=? WHERE hold_id=?", string(raw), record.Digest, id)
	return err
}

func recoveryEligible(r public.ProcessRecoveryRecord) bool {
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

func recoveryTransition(old, next public.ProcessRecoveryRecord) bool {
	if old.Version != next.Version || old.Host != next.Host || len(old.Launches) != len(next.Launches) {
		return false
	}
	byNonce := map[string]public.ProcessLaunchRecord{}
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

func (t *txStore) ApplyProcessRecovery(ctx context.Context, p public.WorkerProcessRecoveryApplyParams, principal string, now func() time.Time, release storage.SchedulerDispatchRelease) (public.WorkerProcessRecoveryApplyResult, error) {
	var zero public.WorkerProcessRecoveryApplyResult
	raw, err := json.Marshal(p)
	if err != nil {
		return zero, err
	}
	p, err = public.DecodeWorkerProcessRecoveryApplyParams(raw)
	if err != nil || principal == "" || now == nil {
		return zero, storage.ErrProcessHoldConflict
	}
	if err = reserveLeaseWriter(ctx, t.tx); err != nil {
		return zero, err
	}
	logical := p
	logical.Observation, logical.Drain = nil, nil
	intent, err := processRecoveryDigest(struct {
		Method    string
		Params    public.WorkerProcessRecoveryApplyParams
		Principal string
	}{public.MethodWorkerProcessRecoveryApply, logical, principal})
	if err != nil {
		return zero, err
	}
	var storedIntent, storedPrincipal, storedHold string
	var receipt []byte
	var fence int64
	err = t.tx.QueryRowContext(ctx, "SELECT intent_digest,principal,hold_id,receipt_json,generation_fence FROM worker_process_recovery_operations WHERE operation_id=?", p.OperationID).Scan(&storedIntent, &storedPrincipal, &storedHold, &receipt, &fence)
	if err == nil {
		r, e := public.DecodeWorkerProcessRecoveryApplyResult(receipt)
		if e != nil {
			return zero, e
		}
		if storedPrincipal != principal || storedHold != p.HoldID || p.ExpectedHoldRevision != r.ExpectedHoldRevision {
			return zero, storage.ErrProcessHoldConflict
		}
		// Origin is immutable even for a read after later campaigns or waiver.
		var host public.ProcessHostIdentity
		if r.Observation != nil {
			host = r.Observation.Host
		} else {
			var frozen []byte
			if e = t.tx.QueryRowContext(ctx, "SELECT recovery_record_json FROM worker_process_holds WHERE hold_id=?", p.HoldID).Scan(&frozen); e != nil {
				return zero, e
			}
			record, e := public.DecodeProcessRecoveryRecord(frozen)
			if e != nil {
				return zero, storage.ErrProcessHoldConflict
			}
			host = record.Host
		}
		if host.DerivationVersion != p.Host.DerivationVersion {
			return zero, storage.ErrProcessRecoveryOriginUnverifiable
		}
		if p.Action != "read_receipt" && storedIntent != intent {
			return zero, storage.ErrProcessHoldConflict
		}
		if host != p.Host {
			return zero, storage.ErrProcessRecoveryOriginMismatch
		}
		r.Replayed = true
		return r, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return zero, err
	}
	var used int
	if err = t.tx.QueryRowContext(ctx, "SELECT count(*) FROM worker_process_holds WHERE release_operation_id=?", p.OperationID).Scan(&used); err != nil {
		return zero, err
	}
	if used != 0 {
		return zero, storage.ErrProcessHoldConflict
	}
	if p.Action == "read_receipt" {
		return zero, storage.ErrProcessRecoveryReceiptNotFound
	}
	h, err := getProcessHold(ctx, t.tx, p.HoldID)
	if err != nil {
		return zero, storage.ErrProcessHoldConflict
	}
	if h.CapacityState != "held" || h.Revision != p.ExpectedHoldRevision {
		return zero, storage.ErrProcessHoldConflict
	}
	var recordRaw []byte
	var digest string
	var pending, owner sql.NullString
	if err = t.tx.QueryRowContext(ctx, "SELECT recovery_record_json,recovery_digest,pending_census_id,pending_census_principal FROM worker_process_holds WHERE hold_id=?", h.ID).Scan(&recordRaw, &digest, &pending, &owner); err != nil {
		return zero, storage.ErrProcessHoldConflict
	}
	record, err := public.DecodeProcessRecoveryRecord(recordRaw)
	if err != nil || record.Digest != digest {
		return zero, storage.ErrProcessHoldConflict
	}
	if record.Host.DerivationVersion != p.Host.DerivationVersion {
		return zero, storage.ErrProcessRecoveryOriginUnverifiable
	}
	if p.RecoveryDigest != digest || !recoveryEligible(record) {
		return zero, storage.ErrProcessHoldConflict
	}
	if record.Host != p.Host {
		return zero, storage.ErrProcessRecoveryOriginMismatch
	}
	g, err := readProcessHoldGrant(ctx, t.tx, h.QueueID)
	if err != nil {
		return zero, storage.ErrProcessHoldConflict
	}
	generation, err := positiveProcessGeneration(h.RetirementGeneration)
	if err != nil {
		return zero, err
	}
	queueRoot := storage.CanonicalQueueRoot(h.Root)
	if g.task != h.TaskID || g.run != h.RunID || g.attempt != h.Attempt || g.worker != h.WorkerID || !storage.LeaseRootAdmits(queueRoot, storage.QueueSessionRoot(queueRoot, g.root)) || g.generation != generation || !g.required {
		return zero, storage.ErrProcessHoldConflict
	}
	at := now().UTC()
	if at.IsZero() {
		return zero, storage.ErrProcessHoldConflict
	}
	r := public.WorkerProcessRecoveryApplyResult{Action: p.Action, OperationID: p.OperationID, HoldID: p.HoldID, ExpectedHoldRevision: p.ExpectedHoldRevision, ResultingHoldRevision: p.ExpectedHoldRevision + 1, RecoveryDigest: digest, State: "held_unknown", RecordedAt: at, QueueEffect: "still_held"}
	fence = generation
	switch p.Action {
	case "begin_census":
		if pending.Valid {
			return zero, storage.ErrProcessHoldConflict
		}
		r.CensusID = p.OperationID
		result, e := t.tx.ExecContext(ctx, "UPDATE worker_process_holds SET pending_census_id=?,pending_census_principal=?,hold_revision=hold_revision+1 WHERE hold_id=? AND hold_revision=? AND capacity_state='held' AND pending_census_id IS NULL", p.OperationID, principal, h.ID, h.Revision)
		if e != nil {
			return zero, e
		}
		if e = requireRowsAffected(result, "admit recovery census", storage.ErrProcessHoldConflict); e != nil {
			return zero, e
		}
	case "finish_census":
		if !pending.Valid || pending.String != p.CensusID || owner.String != principal || p.Observation == nil || p.Drain == nil {
			return zero, storage.ErrProcessHoldConflict
		}
		var beginRaw []byte
		var beginPrincipal string
		if err = t.tx.QueryRowContext(ctx, "SELECT receipt_json,generation_fence,principal FROM worker_process_recovery_operations WHERE operation_id=? AND action='begin_census' AND hold_id=?", p.CensusID, h.ID).Scan(&beginRaw, &fence, &beginPrincipal); err != nil {
			return zero, storage.ErrProcessHoldConflict
		}
		begin, e := public.DecodeWorkerProcessRecoveryApplyResult(beginRaw)
		if e != nil || beginPrincipal != principal || begin.ResultingHoldRevision != h.Revision || begin.RecoveryDigest != digest || fence != generation || fence != g.generation || !recoveryTransition(record, *p.Observation) {
			return zero, storage.ErrProcessHoldConflict
		}
		r.CensusID = p.CensusID
		r.Observation, r.Drain = p.Observation, p.Drain
		r.ProofDigest, err = processRecoveryProofDigest(*p.Drain)
		if err != nil {
			return zero, err
		}
		observed, _ := json.Marshal(p.Observation)
		if p.Drain.State == "proven_drained" {
			r.State = "proven_drained"
			r.QueueEffect, err = t.processHoldReleaseEligibility(context.WithValue(ctx, processHoldCensusKey{}, p.OperationID), *h, g, release, p.OperationID)
			if err != nil {
				return zero, err
			}
			if err = t.fenceResolvedProcessGrant(ctx, *h, g, r.QueueEffect, at); err != nil {
				return zero, err
			}
			proof, _ := json.Marshal(p.Drain)
			if err = compareAndSwapProcessHoldProof(ctx, t, h.ID, h.Revision, proof, at); err != nil {
				return zero, err
			}
			_, err = t.tx.ExecContext(ctx, "UPDATE worker_process_holds SET recovery_record_json=?,recovery_digest=?,pending_census_id=NULL,pending_census_principal=NULL WHERE hold_id=?", string(observed), p.Observation.Digest, h.ID)
		} else {
			_, err = t.tx.ExecContext(ctx, "UPDATE worker_process_holds SET recovery_record_json=?,recovery_digest=?,pending_census_id=NULL,pending_census_principal=NULL,hold_revision=hold_revision+1 WHERE hold_id=? AND hold_revision=? AND capacity_state='held'", string(observed), p.Observation.Digest, h.ID, h.Revision)
		}
		if err != nil {
			return zero, err
		}
	default:
		return zero, storage.ErrProcessHoldConflict
	}
	encoded, err := json.Marshal(r)
	if err != nil {
		return zero, err
	}
	if _, err = public.DecodeWorkerProcessRecoveryApplyResult(encoded); err != nil {
		return zero, err
	}
	_, err = t.tx.ExecContext(ctx, "INSERT INTO worker_process_recovery_operations(operation_id,action,hold_id,principal,intent_digest,generation_fence,receipt_json,recorded_at) VALUES(?,?,?,?,?,?,?,?)", p.OperationID, p.Action, h.ID, principal, intent, fence, string(encoded), formatTime(at))
	return r, err
}

type processHoldCensusKey struct{}

func (t *txStore) fenceResolvedProcessGrant(ctx context.Context, h storage.ProcessHold, g processHoldGrant, effect string, at time.Time) error {
	if effect == "requeued" || g.status != "leased" {
		return nil
	}
	effectHeld, err := retiredEffectUnsettled(ctx, t.tx, h.QueueID)
	if err != nil || effectHeld {
		return err
	}
	advance, guard, args := leaseGenerationAdvance("lease_generation", math.MaxInt64)
	values := append([]any{formatTime(at), h.QueueID, g.generation, h.RunID, h.Attempt}, args...)
	result, err := t.tx.ExecContext(ctx, "UPDATE task_queue SET status='failed',lease_expires_at=NULL,terminal_at=?,"+advance+" WHERE id=? AND lease_generation=? AND run_id=? AND run_attempt=? AND "+guard, values...)
	if err != nil {
		return err
	}
	return requireRowsAffected(result, "fence resolved process grant", storage.ErrProcessHoldConflict)
}
