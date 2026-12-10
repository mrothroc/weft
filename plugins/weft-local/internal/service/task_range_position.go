package service

import (
	"context"
	"encoding/json"
	"fmt"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// ReadTaskRangePosition must run within the caller's store transaction, also
// used for reserve's recheck. Progress unrelated to a state entry is ignored.
func (s *TaskService) ReadTaskRangePosition(ctx context.Context, tx storage.Store, id, storeID string) (daemonproto.TaskRangePosition, error) {
	task, err := tx.GetTask(ctx, id)
	if err != nil {
		return daemonproto.TaskRangePosition{}, err
	}
	if s.workflowDefinitions == nil {
		return daemonproto.TaskRangePosition{}, fmt.Errorf("range workflow lookup unavailable: %w", model.ErrInvalid)
	}
	lookup, ok := s.workflowDefinitions.(interface {
		InTransaction(storage.Store) ProcessDefinitionLookup
	})
	if !ok {
		return daemonproto.TaskRangePosition{}, fmt.Errorf("range workflow transaction binding unavailable: %w", model.ErrInvalid)
	}
	def, err := lookup.InTransaction(tx).ProcessDefinitionForTask(ctx, task)
	if err != nil {
		return daemonproto.TaskRangePosition{}, err
	}
	fingerprint, err := daemonproto.WorkflowDefinitionFingerprint(def)
	if err != nil {
		return daemonproto.TaskRangePosition{}, err
	}
	p := daemonproto.TaskRangePosition{Version: daemonproto.TaskRangePositionVersion, TaskID: id, StoreID: storeID, Status: string(task.Status), Claimant: task.ClaimedBy, UpdatedAt: task.UpdatedAt, ProcessName: def.Name, DefinitionFingerprint: fingerprint}
	rows, err := tx.ListTaskProgress(ctx, storage.TaskProgressFilter{TaskID: id})
	if err != nil {
		return p, err
	}
	for n := len(rows) - 1; n >= 0; n-- {
		var entry struct{ Kind, State, After, Actor string }
		if json.Unmarshal([]byte(rows[n].Notes), &entry) != nil || entry.Kind != "workflow_state_entry" {
			continue
		}
		if entry.State == "" || entry.After != p.Status || entry.Actor == "" || entry.Actor != p.Claimant {
			return p, fmt.Errorf("RANGE_POSITION_CHANGED: state receipt no longer matches task: %w", model.ErrConflict)
		}
		if _, ok := def.States[entry.State]; !ok {
			return p, fmt.Errorf("RANGE_POSITION_CHANGED: recorded state absent from workflow: %w", model.ErrConflict)
		}
		p.RecordedState = &entry.State
		p.ReceiptID = rows[n].ID
		break
	}
	return p, nil
}

func (s *TaskService) checkRangeReserve(ctx context.Context, tx storage.Store, taskID, storeID string, cmd AdhocTaskCommand) error {
	expected := cmd.RangePrecondition
	if expected == nil {
		return nil
	}
	current, err := s.ReadTaskRangePosition(ctx, tx, taskID, storeID)
	if err != nil {
		return err
	}
	old := expected.Position
	sameState := current.RecordedState == nil && old.RecordedState == nil
	if current.RecordedState != nil && old.RecordedState != nil {
		sameState = *current.RecordedState == *old.RecordedState
	}
	if current.TaskID != old.TaskID || current.StoreID != old.StoreID || current.Status != old.Status || current.Claimant != old.Claimant || !current.UpdatedAt.Equal(old.UpdatedAt) || current.ReceiptID != old.ReceiptID || current.ProcessName != old.ProcessName || current.DefinitionFingerprint != old.DefinitionFingerprint || !sameState {
		return fmt.Errorf("RANGE_POSITION_CHANGED: reserve snapshot differs: %w", model.ErrConflict)
	}
	// Mapping was certified by the provider's read handler. The same definition,
	// status and receipt under the task-row CAS keep that answer stable.
	return nil
}
