package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// Historical pending rows already deny lease authority. Their current
// generation may be a scheduler fence, so only exact session history can
// identify the former grant. An unresolved grant stays held without a tuple.
func (l *SQLiteTaskLeaser) reconcilePendingEffects(ctx context.Context, scope string, args []any) error {
	rows, err := l.db.QueryContext(ctx, `SELECT q.id FROM task_queue q INDEXED BY idx_task_queue_status
  WHERE `+pendingEffectRecoveryPredicate+` AND (`+scope+`)`, args...)
	if err != nil {
		return err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return errors.Join(err, rows.Close())
		}
		ids = append(ids, id)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	for _, id := range ids {
		if err := l.reconcilePendingEffect(ctx, id); err != nil {
			return err
		}
	}
	return nil
}

func (l *SQLiteTaskLeaser) reconcilePendingEffect(ctx context.Context, id string) error {
	unlock, err := l.tryEffectSweepLock(ctx, id)
	if err != nil || unlock == nil {
		return err
	}
	defer unlock()
	var recovered *effectRetiredGrant
	err = l.withAcquisitionTx(ctx, nil, func(tx *sql.Tx, _ storage.Store) error {
		if err := reserveLeaseWriter(ctx, tx); err != nil {
			return err
		}
		var err error
		recovered, err = classifyHistoricalPendingEffect(ctx, tx, id)
		return err
	})
	if err != nil || recovered == nil {
		return err
	}
	return l.classifyPendingEffectFromRecord(ctx, *recovered)
}

func (l *SQLiteTaskLeaser) classifyPendingEffectFromRecord(ctx context.Context, grant effectRetiredGrant) error {
	ref := executor.LeaseRef{Token: grant.QueueID, Generation: strconv.FormatInt(grant.Generation, 10)}
	slot, reason := l.lockEffectRecoverySlot(ctx, grant, ref)
	if reason == executor.EffectRecoveryRecordBusy {
		return nil
	}
	if slot != nil {
		defer slot.Close()
		reason = slot.AssessRetired()
	}
	return l.classifyRetiredEffect(ctx, grant, &reason, slot)
}

func classifyHistoricalPendingEffect(ctx context.Context, tx *sql.Tx, id string) (*effectRetiredGrant, error) {
	grant := effectRetiredGrant{QueueID: id}
	var fence int64
	var saved sql.NullString
	err := tx.QueryRowContext(ctx, `SELECT task_id,project_root,COALESCE(run_id,''),COALESCE(leased_by,''),
  COALESCE(lease_expires_at,''),lease_generation,run_attempt,process_host_json,
  external_effect_recovery_workspace_kind,external_effect_recovery_runtime_locator,external_effect_recovery_grant
  FROM task_queue WHERE id=? AND status='pending' AND external_effect_recovery_state='evidence_required'`, id).
		Scan(&grant.TaskID, &grant.Source, &grant.RunID, &grant.Owner, &grant.Expiry, &fence, &grant.Attempt, &grant.Host,
			&grant.WorkspaceKind, &grant.RuntimeLocator, &saved)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var reason string
	if saved.Valid {
		var original effectRetiredGrant
		err := json.Unmarshal([]byte(saved.String), &original)
		if err == nil && original.QueueID == grant.QueueID && original.TaskID == grant.TaskID &&
			original.Source == grant.Source && original.RunID == grant.RunID && original.Owner == grant.Owner &&
			original.Attempt != nil && grant.Attempt != nil && *original.Attempt == *grant.Attempt &&
			original.Generation > 0 && original.Generation <= fence {
			grant = original
		} else {
			reason = unreadableEffectRetirement
		}
	} else {
		generation, err := historicalEffectGeneration(ctx, tx, grant, fence)
		if err != nil {
			return nil, err
		}
		grant.Generation = generation
	}
	if reason == "" {
		reason = grant.missingEvidence()
	}
	if grant.Generation == 0 && reason == "" {
		reason = "historical_grant_unresolved"
	}
	if grant.Generation > 0 {
		raw, err := json.Marshal(grant)
		if err != nil {
			return nil, err
		}
		saved = sql.NullString{String: string(raw), Valid: true}
		if reason == "" {
			// Pending already denies old lease authority. Persist its exact
			// retired identity before taking the record writer lock.
			_, err := tx.ExecContext(ctx, "UPDATE task_queue SET external_effect_recovery_grant=? WHERE id=?", saved, id)
			return &grant, err
		}
		reason, err = preferExactLaunchReason(ctx, tx, grant, reason)
		if err != nil {
			return nil, err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE task_queue SET external_effect_recovery_state='held',
  external_effect_recovery_reason=?,external_effect_recovery_grant=?
  WHERE id=? AND status='pending' AND external_effect_recovery_state='evidence_required'`, reason, saved, id); err != nil {
		return nil, err
	}
	return nil, recordEffectHoldHistory(ctx, tx, grant.TaskID, reason)
}

// historicalEffectGeneration accepts the last attempt's daemon session only
// when its durable lease digest and acquisition identity agree.
func historicalEffectGeneration(ctx context.Context, tx *sql.Tx, grant effectRetiredGrant, fence int64) (int64, error) {
	if grant.Attempt == nil || *grant.Attempt <= 0 || grant.RunID == "" || grant.Owner == "" || grant.Source == "" {
		return 0, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT metadata_json FROM work_sessions WHERE task_id=? AND repo_root=?
  AND execution_source='daemon.worker'
  AND CASE WHEN json_valid(metadata_json) THEN json_extract(metadata_json,'$.lease_queue_row_id') END=?`, grant.TaskID, grant.Source, grant.QueueID)
	if err != nil {
		return 0, err
	}
	defer func() { _ = rows.Close() }()
	var found int64
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return 0, err
		}
		var metadata map[string]string
		if err := json.Unmarshal(raw, &metadata); err != nil {
			continue
		}
		if metadata["lease_root"] != grant.Source || metadata["lease_worker_id"] != grant.Owner ||
			metadata["run_id"] != grant.RunID || metadata["run_attempt"] != strconv.FormatInt(*grant.Attempt, 10) {
			continue
		}
		ref := executor.LeaseRef{Token: grant.QueueID, Generation: metadata["lease_generation"]}
		generation, err := parseLeaseGeneration(ref)
		if err != nil || generation > fence || metadata["lease_id"] != worker.LeaseID(ref) {
			continue
		}
		if found != 0 && found != generation {
			return 0, nil
		}
		found = generation
	}
	return found, rows.Err()
}

func preferExactLaunchReason(ctx context.Context, tx *sql.Tx, grant effectRetiredGrant, gap string) (string, error) {
	reason, err := exactLaunchCustody(ctx, tx, grant)
	if reason == "engine_launch_recorded" {
		return reason, err
	}
	return gap, err
}

// exactLaunchCustody distinguishes launch proof from an exact pending record.
// Only a definitive NotStarted record settles the matching pending nonce.
func exactLaunchCustody(ctx context.Context, tx *sql.Tx, grant effectRetiredGrant) (string, error) {
	if grant.Host == nil || grant.Attempt == nil || *grant.Attempt <= 0 {
		return "launch_evidence_unsettled", nil
	}
	origin, err := daemonproto.DecodeProcessHostIdentity([]byte(*grant.Host))
	if err != nil {
		return "launch_evidence_unsettled", nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT nonce,phase,binding_json,host_json,record_json
  FROM worker_process_launches WHERE queue_id=? AND lease_generation=?`, grant.QueueID, grant.Generation)
	if err != nil {
		return "", err
	}
	defer func() { _ = rows.Close() }()
	type phases struct {
		pending, notStarted bool
		binding             executor.LeaseBinding
	}
	nonces := make(map[string]phases)
	unsettled := false
	for rows.Next() {
		var nonce, phase string
		var rawBinding, rawHost, rawRecord []byte
		if err := rows.Scan(&nonce, &phase, &rawBinding, &rawHost, &rawRecord); err != nil {
			return "", err
		}
		ref := executor.LeaseRef{Token: grant.QueueID, Generation: strconv.FormatInt(grant.Generation, 10)}
		var binding executor.LeaseBinding
		if err := json.Unmarshal(rawBinding, &binding); err != nil || binding.Run.Validate() != nil || binding.TaskID != grant.TaskID ||
			binding.Lease != ref || binding.Run.Lease != ref || binding.Run.RunID != grant.RunID ||
			strconv.FormatUint(binding.Run.Attempt, 10) != strconv.FormatInt(*grant.Attempt, 10) {
			unsettled = true
			continue
		}
		host, err := daemonproto.DecodeProcessHostIdentity(rawHost)
		if err != nil || host != origin {
			unsettled = true
			continue
		}
		record, err := daemonproto.DecodeProcessLaunchRecord(rawRecord)
		if err != nil || record.Nonce != nonce || record.Phase != phase {
			unsettled = true
			continue
		}
		seen := nonces[nonce]
		if (seen.pending || seen.notStarted) && !seen.binding.Equal(binding) {
			unsettled = true
			continue
		}
		seen.binding = binding
		switch {
		case phase == "launch_pending":
			seen.pending = true
		case phase == "finished" && record.Evidence.NotStarted && record.Evidence.DrainKnown && record.Uncertainty == "none":
			seen.notStarted = true
		case phase == "running" || (record.Evidence.Joined && record.Uncertainty != "sticky" && record.Evidence.Leader.PID > 1):
			return "engine_launch_recorded", nil
		default:
			unsettled = true
			continue
		}
		nonces[nonce] = seen
	}
	for _, seen := range nonces {
		unsettled = unsettled || !seen.pending || !seen.notStarted
	}
	if unsettled {
		return "launch_evidence_unsettled", rows.Err()
	}
	return "", rows.Err()
}
