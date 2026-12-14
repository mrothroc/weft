package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"
)

// runAttemptAdvance owns acquisition epochs independently of generation fencing.
func runAttemptAdvance() string { return "run_attempt = run_attempt + 1" }
func runAttemptHeadroom(prefix string) string {
	return "typeof(" + prefix + "run_attempt)='integer' AND " + prefix + "run_attempt>=0 AND " + prefix + "run_attempt<9223372036854775807"
}

// ConfigureExternalEffectWorkspaceKind captures the provisioner on a new
// registration before the leaser is published.
func (l *SQLiteTaskLeaser) ConfigureExternalEffectWorkspaceKind(kind string) {
	l.externalEffectWorkspaceKind = kind
}

// ConfigureExternalEffectRuntimeLocator captures an immutable registration fact.
func (l *SQLiteTaskLeaser) ConfigureExternalEffectRuntimeLocator(locator string) {
	l.externalEffectRuntimeLocator = locator
}

// ConfigureBoundAdmissionContract records proof from the unpublished binding.
func (l *SQLiteTaskLeaser) ConfigureBoundAdmissionContract(proven bool) {
	l.boundAdmissionContract = proven
}

// grantAdmission is the sole provisional allocation implementation. Its caller
// owns the writer transaction, preparation and publication after commit.
func (l *SQLiteTaskLeaser) grantAdmission(ctx context.Context, tx *sql.Tx, now, expiry time.Time, rootFilter string, rootArgs []any, runVersion int) (*QueueLeaseRecord, error) {
	if err := l.processCapacityAvailable(ctx, tx); err != nil {
		return nil, err
	}
	if err := l.checkProcessWorkspaceAdmission(ctx, tx); err != nil {
		return nil, err
	}
	// An expired tmpdir grant that reported nothing is held before selection,
	// so a grant that expired after this poll's committed hold is never
	// re-acquired either.
	if _, err := l.holdExpiredTmpdirGrantsInTx(ctx, tx, now, rootFilter, rootArgs); err != nil {
		return nil, err
	}
	// Reserve the writer before repeating typed validation. Other pollers can
	// have consumed or changed the hinted candidate before this transaction.
	selected, err := l.selectAdmission(ctx, tx, now, rootFilter, rootArgs)
	if err != nil {
		return nil, err
	}
	// A scheduler-linked expired grant must pass the same exact recovery owner
	// as cold reconciliation before allocation. Bare queue callers cannot skip it.
	var unrecovered int
	if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM task_queue q WHERE q.id=? AND q.status='leased' AND `+normalizedQueueExpiry("q.lease_expires_at")+`<=? AND EXISTS(SELECT 1 FROM dispatch_lifecycle_receipts r WHERE r.run_id=q.run_id AND r.effect_kind='scheduler_transfer')`, selected, timefmt.Format(now)).Scan(&unrecovered); err != nil {
		return nil, err
	}
	if unrecovered != 0 {
		return nil, lifecycleRefusal(daemonproto.ErrorKindLifecycleRequired)
	}
	candidate, candidateArgs := l.admissionCandidateSQL(now, rootFilter, rootArgs)
	generationSet, _, _ := leaseGenerationAdvance("lease_generation", math.MaxInt64)
	processVersion, processHost := processRecoveryGrantSelection(ctx)
	effectState := "evidence_required"
	switch l.externalEffectWorkspaceKind {
	case daemonproto.ExternalEffectWorkspaceTmpdir, daemonproto.ExternalEffectWorkspaceProject:
		effectState = "out_of_scope"
	}
	locator := ""
	if l.externalEffectWorkspaceKind == daemonproto.ExternalEffectWorkspaceManaged {
		locator = l.externalEffectRuntimeLocator
	}
	values := []any{processVersion, processHost, queueStatusLeased, l.workerID, timefmt.Format(now), timefmt.Format(expiry), runVersion, l.processDrainProvider != "", effectState, l.externalEffectWorkspaceKind, locator, l.boundAdmissionContract}
	values = append(values, candidateArgs...)
	values = append(values, selected)
	var record QueueLeaseRecord
	var generation int64
	err = tx.QueryRowContext(ctx, `UPDATE task_queue SET process_drain_version=?,process_host_json=?,status=?,leased_by=?,leased_at=?,lease_expires_at=?,grant_run_contract_version=?,process_drain_hold_required=?,external_effect_recovery_state=?,external_effect_recovery_workspace_kind=NULLIF(?,''),external_effect_recovery_grant=NULL,external_effect_recovery_reason=NULL,external_effect_recovery_runtime_locator=NULLIF(?,''),grant_acknowledgement_state=CASE WHEN ? AND trim(task_id)<>'' THEN 'unacknowledged' ELSE 'unknown' END,`+generationSet+`,`+runAttemptAdvance()+` WHERE id=(SELECT q.id`+candidate+` AND q.id=?) RETURNING id,task_id,task_spec,lease_generation`, values...).Scan(&record.RowID, &record.TaskID, &record.RawPayload, &generation)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrQueueEmpty
	}
	if err != nil {
		return nil, fmt.Errorf("lease task: %w", err)
	}
	if l.externalEffectWorkspaceKind == daemonproto.ExternalEffectWorkspaceTmpdir {
		if err = recordTmpdirAllocation(ctx, tx, l.externalEffectRuntimeLocator, record.RowID, generation); err != nil {
			return nil, err
		}
	}
	record.ProcessDrainVersion = processVersion
	if processHost != nil {
		if err = json.Unmarshal([]byte(processHost.(string)), &record.ProcessHost); err != nil {
			return nil, err
		}
	}
	record.LeaseToken = record.RowID
	record.LeaseGeneration = strconv.FormatInt(generation, 10)
	record.LeaseTimeout = l.leaseDuration
	record.Run, err = readQueueRun(ctx, tx, executor.LeaseRef{Token: record.RowID, Generation: record.LeaseGeneration})
	if err != nil {
		return nil, err
	}
	return &record, nil
}

// A retired queue row carries a new authority fence, but its process hold
// still belongs to the generation that could have launched a process.
func processHoldMatchesOriginalGrantSQL() string {
	return `h.queue_id=q.id AND h.run_id=q.run_id AND h.run_attempt=q.run_attempt
		AND h.lease_generation=COALESCE(` + effectOriginalGenerationSQL("q.external_effect_recovery_grant") + `,q.lease_generation)`
}

// admissionCandidateSQL owns the eligibility used by selection and the grant
// UPDATE, including root, task state, run identity and allocation headroom.
func (l *SQLiteTaskLeaser) admissionCandidateSQL(now time.Time, rootFilter string, rootArgs []any) (string, []any) {
	engineFilter, engineArgs := l.engineAdmissionSQL()
	args := append([]any(nil), rootArgs...)
	for _, status := range workStateAllowlist {
		args = append(args, string(status))
	}
	_, generationGuard, generationArgs := leaseGenerationAdvance("q.lease_generation", math.MaxInt64)
	args = append(args, generationArgs...)
	args = append(args, queueStatusPending, queueStatusLeased, timefmt.Format(now))
	args = append(args, engineArgs...)
	candidate := ` FROM task_queue q LEFT JOIN tasks t ON t.id=q.task_id WHERE 1=1 ` + rootFilter + `
 AND (t.id IS NULL OR t.status IN (` + workStateStatusList() + `))
 AND NOT EXISTS(SELECT 1 FROM worker_process_holds ph WHERE ph.task_id=q.task_id AND ph.capacity_state='held')
 AND (NOT (q.status='leased' AND q.process_drain_hold_required=1) OR EXISTS(SELECT 1 FROM worker_process_holds h WHERE ` + processHoldMatchesOriginalGrantSQL() + ` AND h.capacity_state IN ('proven_drained','operator_released_unproven')))
 AND q.external_effect_recovery_state IN ('out_of_scope','pre_entry_verified')
 AND ` + poolTaskExclusiveSQL("q.task_id") + `
 AND ` + admissionShapePredicate("q.") + ` AND ` + runAttemptHeadroom("q.") + ` AND ` + generationGuard + `
 AND (q.status=? OR (q.status=? AND q.lease_expires_at IS NOT NULL AND ` + normalizedQueueExpiry("q.lease_expires_at") + `<=?)) AND ` + engineFilter
	if !l.continuation {
		candidate += " AND NOT EXISTS(SELECT 1 FROM run_continuations rc WHERE rc.target_run=q.run_id)"
	}
	return candidate, args
}

type admissionSQL interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// selectAdmission stops at the first typed-valid candidate. Only when none
// exists does it diagnose a retained legacy row, without inventing identity.
func (l *SQLiteTaskLeaser) selectAdmission(ctx context.Context, q admissionSQL, now time.Time, rootFilter string, rootArgs []any) (string, error) {
	candidate, args := l.admissionCandidateSQL(now, rootFilter, rootArgs)
	rows, err := q.QueryContext(ctx, `SELECT q.id,q.task_spec,q.admission_key,q.run_id,q.dispatched_at,q.placement,q.predecessor_run_id,`+queueEngineExpression+candidate+` ORDER BY q.priority DESC,q.created_at,q.id`, args...)
	if err != nil {
		return "", err
	}
	var selected string
	for rows.Next() {
		var id, key, dispatched string
		var raw []byte
		var predecessor, sqlEngine sql.NullString
		run := executor.RunAdmission{}
		if err := rows.Scan(&id, &raw, &key, &run.RunID, &dispatched, &run.Placement, &predecessor, &sqlEngine); err != nil {
			return "", errors.Join(err, rows.Close())
		}
		run.DispatchedAt, err = timefmt.Parse(dispatched)
		run.PredecessorRunID = predecessor.String
		if err == nil && validatePoolAdmission(key, run) == nil && l.payloadEngineAdmits(ctx, raw, sqlEngine) {
			selected = id
			break
		}
	}
	readErr := rows.Err()
	if err := errors.Join(readErr, rows.Close()); err != nil {
		return "", err
	}
	if selected == "" {
		legacyArgs := append([]any(nil), rootArgs...)
		for _, status := range workStateAllowlist {
			legacyArgs = append(legacyArgs, string(status))
		}
		legacyArgs = append(legacyArgs, timefmt.Format(now))
		engineFilter, engineArgs := l.engineAdmissionSQL()
		legacyArgs = append(legacyArgs, engineArgs...)
		legacyRows, err := q.QueryContext(ctx, `SELECT q.id,COALESCE(CAST(q.lease_generation AS TEXT),''),COALESCE(q.task_id,''),q.task_spec,`+queueEngineExpression+` FROM task_queue q LEFT JOIN tasks t ON t.id=q.task_id WHERE 1=1 `+rootFilter+` AND (t.id IS NULL OR t.status IN (`+workStateStatusList()+`)) AND NOT (`+admissionShapePredicate("q.")+`) AND (q.status='pending' OR (q.status='leased' AND `+normalizedQueueExpiry("q.lease_expires_at")+`<=?)) AND `+engineFilter+` ORDER BY q.created_at,q.id`, legacyArgs...)
		if err != nil {
			return "", err
		}
		var legacy *RunIdentityRequiredError
		for legacyRows.Next() {
			var id, generation, taskID string
			var raw []byte
			var sqlEngine sql.NullString
			if err := legacyRows.Scan(&id, &generation, &taskID, &raw, &sqlEngine); err != nil {
				return "", errors.Join(err, legacyRows.Close())
			}
			if l.payloadEngineAdmits(ctx, raw, sqlEngine) {
				legacy = newRunIdentityRequired(id, generation, taskID)
				break
			}
		}
		if err := errors.Join(legacyRows.Err(), legacyRows.Close()); err != nil {
			return "", err
		}
		if legacy != nil {
			return "", legacy
		}

		return "", ErrQueueEmpty
	}
	return selected, nil
}

func (l *SQLiteTaskLeaser) processCapacityAvailable(ctx context.Context, tx *sql.Tx) error {
	if l.processDrainProvider == "" {
		return nil
	}
	var n int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM worker_process_holds WHERE worker_id=? AND capacity_state='held'", l.workerID).Scan(&n); err != nil {
		return err
	}
	if n >= l.processDrainMaxParallel {
		return ErrQueueEmpty
	}
	// Effect custody keeps the queue row leased for inspection. Any process
	// debt for that grant has its own capacity row, counted above.
	rows, err := tx.QueryContext(ctx, `SELECT id,lease_generation,project_root,process_drain_hold_required FROM task_queue q WHERE leased_by=? AND status='leased' AND external_effect_recovery_state<>'held' AND NOT EXISTS(SELECT 1 FROM worker_process_holds h WHERE `+processHoldMatchesOriginalGrantSQL()+` AND h.capacity_state IN ('held','proven_drained','operator_released_unproven'))`, l.workerID)
	if err != nil {
		return err
	}
	type grant struct {
		id, root   string
		generation int64
		required   bool
	}
	var grants []grant
	for rows.Next() {
		var g grant
		if err = rows.Scan(&g.id, &g.generation, &g.root, &g.required); err != nil {
			_ = rows.Close()
			return err
		}
		grants = append(grants, g)
	}
	if err = errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	for _, g := range grants {
		live := 1
		if !g.required {
			predicate, args := leaseLivenessPredicate(executor.LeaseRef{Token: g.id, Generation: strconv.FormatInt(g.generation, 10)}, g.generation, g.root, l.now().UTC())
			if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM task_queue WHERE "+predicate, args...).Scan(&live); err != nil {
				return err
			}
		}
		n += live
		if n >= l.processDrainMaxParallel {
			return ErrQueueEmpty
		}
	}
	return nil
}

func (l *SQLiteTaskLeaser) ConfigureContinuation(enabled bool) { l.continuation = enabled }
