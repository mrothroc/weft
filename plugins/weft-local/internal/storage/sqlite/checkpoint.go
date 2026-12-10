package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

// SQLiteCheckpointStore implements executor.CheckpointStore using a local
// SQLite database. It follows the same pattern as SQLiteTaskLeaser: a focused
// type wrapping *sql.DB rather than extending SQLiteStore.
type SQLiteCheckpointStore struct {
	db     *sql.DB
	leaser *SQLiteTaskLeaser
}

var _ executor.CheckpointStore = (*SQLiteCheckpointStore)(nil)

// NewSQLiteCheckpointStore creates a checkpoint store backed by the given
// SQLite database. The database must have the gate_checkpoints table
// (schema v23+).
func NewSQLiteCheckpointStore(db *sql.DB) *SQLiteCheckpointStore {
	return &SQLiteCheckpointStore{db: db}
}

// SaveCheckpoint persists a gate checkpoint using upsert semantics.
// If a checkpoint already exists for the same task_id, its invocations are merged.
func (s *SQLiteCheckpointStore) SaveCheckpoint(ctx context.Context, cp executor.GateCheckpoint) error {
	if loss := executor.LeaseLossFromContext(ctx); loss != nil {
		return loss
	}
	if binding, bound := executor.LeaseBindingFromContext(ctx); bound {
		if s.leaser == nil {
			return errors.New("bound checkpoint requires authenticated provider scope")
		}
		if binding.TaskID != cp.TaskID || binding.ExecutionID != cp.ExecutionID || binding.Lease.Token != cp.LeaseToken || binding.Lease.Generation != cp.LeaseGeneration {
			return errors.New("checkpoint capture mismatch")
		}
		if ctx.Value(leaseTransactionKey{}) == nil {
			return s.checkpointMutation(ctx, cp.TaskID, false, func(scoped context.Context) error { return s.SaveCheckpoint(scoped, cp) })
		}
	}

	passedGatesJSON, err := json.Marshal(cp.PassedGates)
	if err != nil {
		return fmt.Errorf("save checkpoint %s: marshal passed_gates: %w", cp.TaskID, err)
	}

	stageOutput := cp.StageOutput
	if stageOutput == nil {
		stageOutput = json.RawMessage("{}")
	}

	gateNamesJSON, err := json.Marshal(cp.GateNames)
	if err != nil {
		return fmt.Errorf("save checkpoint %s: marshal gate_names: %w", cp.TaskID, err)
	}

	query := s.checkpointSQL(ctx)
	var tx *storeTx
	if _, ok := query.(*sql.Tx); !ok {
		tx, err = beginStoreTx(ctx, s.db, nil)
		if err != nil {
			return fmt.Errorf("save checkpoint %s: %w", cp.TaskID, err)
		}
		defer func() { _ = tx.Rollback() }()
		query = tx.Tx
	}

	if tx != nil {
		if err := reserveLeaseWriter(ctx, tx.Tx); err != nil {
			return err
		}
	}
	resetLedger := false
	if held, e := processTaskHeld(ctx, query, cp.TaskID); e != nil {
		return e
	} else if held {
		resetLedger, err = s.isolatedCheckpointProjection(ctx, query, cp.TaskID, cp.WorkspacePath)
		if err != nil {
			return err
		}
	}
	var invocationsRaw string
	if !resetLedger {
		err = query.QueryRowContext(ctx, `SELECT gate_invocations FROM gate_checkpoints WHERE task_id=?`, cp.TaskID).Scan(&invocationsRaw)
	} else {
		err = nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("save checkpoint %s: %w", cp.TaskID, err)
	}
	invocations, err := decodeCheckpointInvocations(invocationsRaw)
	if err != nil {
		return fmt.Errorf("save checkpoint %s: %w", cp.TaskID, err)
	}
	indices := make(map[string]int, len(invocations))
	for i, inv := range invocations {
		indices[inv.InvocationID] = i
	}
	for _, inv := range cp.Invocations {
		if i, ok := indices[inv.InvocationID]; ok {
			if invocations[i].Status != executor.GateInvocationHumanBlocked || inv.Status == executor.GateInvocationHumanBlocked {
				invocations[i] = inv
			}
		} else {
			indices[inv.InvocationID] = len(invocations)
			invocations = append(invocations, inv)
		}
	}
	if len(invocations) == 0 {
		invocations = []executor.GateInvocation{}
	}
	invocationsJSON, err := json.Marshal(invocations)
	if err != nil {
		return fmt.Errorf("save checkpoint %s: marshal gate_invocations: %w", cp.TaskID, err)
	}

	// A live core-pool worktree clearance hold refuses a NEW reference to the
	// path in the SAME transaction that would write it. The shared helper also
	// covers a path-less or uncanonicalizable checkpoint for the held task, the
	// way worktreeRecoveryReferences does.
	if live, holdErr := liveWorktreeClearanceFor(ctx, query, cp.WorkspacePath, cp.TaskID, time.Now()); holdErr != nil {
		return fmt.Errorf("save checkpoint %s: %w", cp.TaskID, holdErr)
	} else if live {
		return fmt.Errorf("save checkpoint %s: %w", cp.TaskID, ErrWorktreeClearanceHeld)
	}

	_, err = query.ExecContext(ctx,
		`INSERT OR REPLACE INTO gate_checkpoints
		 (task_id, lease_token, workspace_path, workspace_uri, passed_gates, stage_output, retry_count, gate_names, created_at, expires_at, required_engine, model, execution_id, lease_generation, command_id, gate_invocations)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		cp.TaskID,
		cp.LeaseToken,
		cp.WorkspacePath,
		cp.WorkspaceURI,
		string(passedGatesJSON),
		string(stageOutput),
		cp.RetryCount,
		string(gateNamesJSON),
		// timefmt-format-allow: gate_checkpoints.created_at is second-precision RFC3339, written and read symmetrically and NEVER SQL-compared (queries are WHERE task_id=? / full scan); audited-out of v40->v41 canonicalization
		cp.CreatedAt.Format(time.RFC3339),
		// timefmt-format-allow: gate_checkpoints.expires_at is second-precision RFC3339, never SQL-compared (expiry is evaluated in Go after Load); audited-out of v40->v41 canonicalization
		cp.ExpiresAt.Format(time.RFC3339),
		cp.RequiredEngine,
		cp.Model,
		cp.ExecutionID,
		cp.LeaseGeneration,
		cp.CommandID,
		string(invocationsJSON),
	)
	if err != nil {
		return fmt.Errorf("save checkpoint %s: %w", cp.TaskID, err)
	}

	if tx != nil {
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("save checkpoint %s: %w", cp.TaskID, err)
		}
	}
	return nil
}

// LoadCheckpoint retrieves the checkpoint for the given task_id.
// Returns model.ErrNotFound if no checkpoint exists.
func (s *SQLiteCheckpointStore) LoadCheckpoint(ctx context.Context, taskID string) (*executor.GateCheckpoint, error) {
	var (
		leaseToken      string
		workspacePath   string
		workspaceURI    string
		passedGatesRaw  string
		stageOutputRaw  string
		retryCount      int
		gateNamesRaw    string
		createdAtStr    string
		expiresAtStr    string
		requiredEngine  string
		modelName       string
		executionID     string
		leaseGeneration string
		commandID       string
		invocationsRaw  string
	)

	err := s.db.QueryRowContext(ctx,
		`SELECT lease_token, workspace_path, workspace_uri, passed_gates, stage_output, retry_count, gate_names, created_at, expires_at, required_engine, model, execution_id, lease_generation, command_id, gate_invocations
		 FROM gate_checkpoints WHERE task_id = ?`,
		taskID,
	).Scan(&leaseToken, &workspacePath, &workspaceURI, &passedGatesRaw, &stageOutputRaw, &retryCount, &gateNamesRaw, &createdAtStr, &expiresAtStr, &requiredEngine, &modelName, &executionID, &leaseGeneration, &commandID, &invocationsRaw)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, model.ErrNotFound
		}
		return nil, fmt.Errorf("load checkpoint %s: %w", taskID, err)
	}

	var passedGates []gate.GateResult
	if err := json.Unmarshal([]byte(passedGatesRaw), &passedGates); err != nil {
		return nil, fmt.Errorf("load checkpoint %s: unmarshal passed_gates: %w", taskID, err)
	}

	var gateNames []string
	if gateNamesRaw != "" {
		if err := json.Unmarshal([]byte(gateNamesRaw), &gateNames); err != nil {
			return nil, fmt.Errorf("load checkpoint %s: unmarshal gate_names: %w", taskID, err)
		}
	}

	createdAt, err := time.Parse(time.RFC3339, createdAtStr)
	if err != nil {
		return nil, fmt.Errorf("load checkpoint %s: parse created_at: %w", taskID, err)
	}

	expiresAt, err := time.Parse(time.RFC3339, expiresAtStr)
	if err != nil {
		return nil, fmt.Errorf("load checkpoint %s: parse expires_at: %w", taskID, err)
	}

	invocations, err := decodeCheckpointInvocations(invocationsRaw)
	if err != nil {
		return nil, fmt.Errorf("load checkpoint %s: %w", taskID, err)
	}

	return &executor.GateCheckpoint{
		CommandID:       commandID,
		Invocations:     invocations,
		TaskID:          taskID,
		LeaseToken:      leaseToken,
		WorkspacePath:   workspacePath,
		WorkspaceURI:    workspaceURI,
		PassedGates:     passedGates,
		StageOutput:     json.RawMessage(stageOutputRaw),
		RetryCount:      retryCount,
		GateNames:       gateNames,
		CreatedAt:       createdAt,
		ExpiresAt:       expiresAt,
		RequiredEngine:  requiredEngine,
		Model:           modelName,
		ExecutionID:     executionID,
		LeaseGeneration: leaseGeneration,
	}, nil
}

// DeleteCheckpoint removes the checkpoint for the given task_id.
// Idempotent: returns nil if no checkpoint exists.
func (s *SQLiteCheckpointStore) DeleteCheckpoint(ctx context.Context, taskID string) error {
	if loss := executor.LeaseLossFromContext(ctx); loss != nil {
		return loss
	}
	if binding, bound := executor.LeaseBindingFromContext(ctx); bound {
		if s.leaser == nil {
			return errors.New("bound checkpoint requires authenticated provider scope")
		}
		if ctx.Value(leaseTransactionKey{}) == nil {
			return s.checkpointMutation(ctx, taskID, true, func(scoped context.Context) error { return s.DeleteCheckpoint(scoped, taskID) })
		}
		// A worker never deletes a checkpoint holding a blocked gate
		// invocation; an operator's unbound delete below still can.
		query := s.checkpointSQL(ctx)
		if held, e := processTaskHeld(ctx, query, taskID); e != nil {
			return e
		} else if held {
			reset, err := s.isolatedCheckpointProjection(ctx, query, taskID, "")
			if err != nil || reset {
				return executor.ErrCheckpointRetained
			}
		}
		result, err := query.ExecContext(ctx, `DELETE FROM gate_checkpoints WHERE task_id=? AND lease_token=? AND lease_generation=? AND execution_id=? AND NOT EXISTS (SELECT 1 FROM json_each(CASE WHEN json_valid(gate_invocations) THEN gate_invocations ELSE '[]' END) WHERE json_extract(value,'$.status')='HUMAN_BLOCKED')`, taskID, binding.Lease.Token, binding.Lease.Generation, binding.ExecutionID)
		if err != nil {
			return fmt.Errorf("delete checkpoint %s: %w", taskID, err)
		}
		deleted, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("delete checkpoint %s: %w", taskID, err)
		}
		if deleted == 0 {
			var exists int
			err := query.QueryRowContext(ctx, `SELECT 1 FROM gate_checkpoints WHERE task_id=? AND lease_token=? AND lease_generation=? AND execution_id=?`, taskID, binding.Lease.Token, binding.Lease.Generation, binding.ExecutionID).Scan(&exists)
			if err == nil {
				return fmt.Errorf("delete checkpoint %s: %w", taskID, executor.ErrCheckpointRetained)
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("delete checkpoint %s: %w", taskID, err)
			}
		}
		return nil
	}

	tx, err := beginStoreTx(ctx, s.db, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err = reserveLeaseWriter(ctx, tx.Tx); err != nil {
		return err
	}
	if held, e := processTaskHeld(ctx, tx.Tx, taskID); e != nil {
		return e
	} else if held {
		return executor.ErrCheckpointRetained
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM gate_checkpoints WHERE task_id=?", taskID); err != nil {
		return err
	}
	return tx.Commit()
}

// ListCheckpoints returns all stored checkpoints. Used on worker startup
// to enumerate pending checkpoints for resume or cleanup.
func (s *SQLiteCheckpointStore) ListCheckpoints(ctx context.Context) ([]executor.GateCheckpoint, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT task_id, lease_token, workspace_path, workspace_uri, passed_gates, stage_output, retry_count, gate_names, created_at, expires_at, required_engine, model, execution_id, lease_generation, command_id, gate_invocations
		 FROM gate_checkpoints WHERE NOT EXISTS(SELECT 1 FROM worker_process_holds h WHERE h.task_id=gate_checkpoints.task_id AND h.material_state='unknown')`)
	if err != nil {
		return nil, fmt.Errorf("list checkpoints: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var results []executor.GateCheckpoint
	for rows.Next() {
		var (
			taskID          string
			leaseToken      string
			workspacePath   string
			workspaceURI    string
			passedGatesRaw  string
			stageOutputRaw  string
			retryCount      int
			gateNamesRaw    string
			createdAtStr    string
			expiresAtStr    string
			requiredEngine  string
			modelName       string
			executionID     string
			leaseGeneration string
			commandID       string
			invocationsRaw  string
		)

		if err := rows.Scan(&taskID, &leaseToken, &workspacePath, &workspaceURI, &passedGatesRaw, &stageOutputRaw, &retryCount, &gateNamesRaw, &createdAtStr, &expiresAtStr, &requiredEngine, &modelName, &executionID, &leaseGeneration, &commandID, &invocationsRaw); err != nil {
			return nil, fmt.Errorf("list checkpoints: scan row: %w", err)
		}

		var passedGates []gate.GateResult
		if err := json.Unmarshal([]byte(passedGatesRaw), &passedGates); err != nil {
			return nil, fmt.Errorf("list checkpoints: unmarshal passed_gates for %s: %w", taskID, err)
		}

		var gateNames []string
		if gateNamesRaw != "" {
			if err := json.Unmarshal([]byte(gateNamesRaw), &gateNames); err != nil {
				return nil, fmt.Errorf("list checkpoints: unmarshal gate_names for %s: %w", taskID, err)
			}
		}

		createdAt, err := time.Parse(time.RFC3339, createdAtStr)
		if err != nil {
			return nil, fmt.Errorf("list checkpoints: parse created_at for %s: %w", taskID, err)
		}

		expiresAt, err := time.Parse(time.RFC3339, expiresAtStr)
		if err != nil {
			return nil, fmt.Errorf("list checkpoints: parse expires_at for %s: %w", taskID, err)
		}

		invocations, err := decodeCheckpointInvocations(invocationsRaw)
		if err != nil {
			return nil, fmt.Errorf("list checkpoints: %s: %w", taskID, err)
		}

		results = append(results, executor.GateCheckpoint{
			CommandID:       commandID,
			Invocations:     invocations,
			TaskID:          taskID,
			LeaseToken:      leaseToken,
			WorkspacePath:   workspacePath,
			WorkspaceURI:    workspaceURI,
			PassedGates:     passedGates,
			StageOutput:     json.RawMessage(stageOutputRaw),
			RetryCount:      retryCount,
			GateNames:       gateNames,
			CreatedAt:       createdAt,
			ExpiresAt:       expiresAt,
			RequiredEngine:  requiredEngine,
			Model:           modelName,
			ExecutionID:     executionID,
			LeaseGeneration: leaseGeneration,
		})
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list checkpoints: rows iteration: %w", err)
	}

	return results, nil
}

// decodeCheckpointInvocations reads the stored invocation list; an empty
// value or list is no invocations, matching gate_names.
func decodeCheckpointInvocations(raw string) ([]executor.GateInvocation, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	var invocations []executor.GateInvocation
	if err := json.Unmarshal([]byte(raw), &invocations); err != nil {
		return nil, fmt.Errorf("unmarshal gate_invocations: %w", err)
	}
	if len(invocations) == 0 {
		return nil, nil
	}
	return invocations, nil
}

// A released hold keeps the complete original record, so an authenticated
// isolated successor can own the active task projection without inheriting the
// old ledger. This authorizes no held material deletion or automatic resume.
func (s *SQLiteCheckpointStore) isolatedCheckpointProjection(ctx context.Context, q queueSQL, taskID, target string) (bool, error) {
	denied := executor.ErrCheckpointRetained
	binding, bound := executor.LeaseBindingFromContext(ctx)
	native, inside := ctx.Value(leaseTransactionKey{}).(leaseTransaction)
	writer, ok := q.(*sql.Tx)
	if !bound || !inside || !ok || writer != native.tx || s.leaser == nil || s.leaser.processWorkspaceProfile != public.ProcessDrainWorkspaceLeaseIsolated || binding.TaskID != taskID || binding.ExecutionID == "" {
		return false, denied
	}
	holds, err := listProcessHolds(ctx, writer)
	if err != nil {
		return false, denied
	}
	var activeToken, activeGeneration, activeExecution, activeRoot string
	err = writer.QueryRowContext(ctx, `SELECT lease_token,lease_generation,execution_id,workspace_path FROM gate_checkpoints WHERE task_id=?`, taskID).Scan(&activeToken, &activeGeneration, &activeExecution, &activeRoot)
	absent := errors.Is(err, sql.ErrNoRows)
	if err != nil && !absent {
		return false, denied
	}
	own := !absent && activeToken == binding.Lease.Token && activeGeneration == binding.Lease.Generation && activeExecution == binding.ExecutionID
	if target == "" {
		target = activeRoot
	}
	destination, err := canonicalProcessMaterialRoot(target)
	if err != nil {
		return false, denied
	}
	oldProjection := absent
	found := false
	for _, h := range holds {
		if h.TaskID != taskID || h.MaterialState != "unknown" {
			continue
		}
		found = true
		if h.CapacityState != "operator_released_unproven" || h.CheckpointState == "unavailable" || (h.Lease == binding.Lease && h.ExecutionID == binding.ExecutionID) {
			return false, denied
		}
		anchor, err := canonicalProcessMaterialRoot(h.MaterialRoot)
		if err != nil || processMaterialContains(anchor, destination) || processMaterialContains(destination, anchor) {
			return false, denied
		}
		if !absent && h.CheckpointState == "retained" && activeToken == h.Lease.Token && activeGeneration == h.Lease.Generation && activeExecution == h.ExecutionID {
			oldProjection = true
		}
	}
	if !found || (!own && !oldProjection) {
		return false, denied
	}
	return !own, nil
}
