package service

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// RecordGateEvaluation appends an audit record without LogProgress's lifecycle
// or work-log side effects. Acknowledgement follows the transaction commit.
func (s *TaskService) RecordGateEvaluation(ctx context.Context, taskID, agentID string, record executor.GateEvaluationRecord) error {
	if taskID == "" || record.TaskID != taskID || record.GateName == "" || strings.TrimSpace(agentID) == "" {
		return fmt.Errorf("invalid gate evaluation identity: %w", model.ErrInvalid)
	}
	if s.deps.Audit.Progress == nil {
		return fmt.Errorf("gate evaluation audit store unavailable")
	}
	notes, err := json.Marshal(struct {
		Kind   string                        `json:"kind"`
		Record executor.GateEvaluationRecord `json:"record"`
	}{"gate_evaluation", record})
	if err != nil {
		return err
	}
	return s.auditTransaction(ctx, func(store storage.Store) error {
		current, err := store.GetTask(ctx, taskID)
		if err != nil {
			return err
		}
		if current.ClaimedBy != agentID {
			return fmt.Errorf("gate evaluation owner mismatch: %w", &TaskOwnerMismatch{TaskID: taskID})
		}
		rows, err := store.ListTaskProgress(ctx, storage.TaskProgressFilter{TaskID: taskID})
		if err != nil {
			return err
		}
		percentage := 0
		if len(rows) > 0 {
			percentage = rows[len(rows)-1].Percentage
		}
		_, err = store.CreateTaskProgress(ctx, model.CreateTaskProgress{TaskID: taskID, Percentage: percentage, Notes: string(notes)})
		return err
	})
}
