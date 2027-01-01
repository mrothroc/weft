package service

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// GateEvaluationAudit preserves the recorded verdict and its durable receipt.
type GateEvaluationAudit struct {
	executor.GateEvaluationRecord
	ProgressID string
	LoggedAt   time.Time
}

// GateEvaluationHistory distinguishes an empty history from an unconfigured port.
type GateEvaluationHistory struct {
	Configured bool
	Records    []GateEvaluationAudit
}

// ListGateEvaluations reads one task's audit without changing its lifecycle.
// Filtering precedes public pagination because progress also contains free text.
func (s *TaskService) ListGateEvaluations(ctx context.Context, taskID string) (GateEvaluationHistory, error) {
	if _, err := s.deps.CRUD.Store.GetTask(ctx, taskID); err != nil {
		return GateEvaluationHistory{}, err
	}
	if s.deps.Audit.Progress == nil {
		return GateEvaluationHistory{}, nil
	}
	rows, err := s.deps.Audit.Progress.ListTaskProgress(ctx, storage.TaskProgressFilter{TaskID: taskID})
	if err != nil {
		return GateEvaluationHistory{}, err
	}
	history := GateEvaluationHistory{Configured: true, Records: make([]GateEvaluationAudit, 0)}
	for _, row := range rows {
		if err := ctx.Err(); err != nil {
			return GateEvaluationHistory{}, err
		}
		record, err := decodeGateAudit(row, taskID)
		if err != nil {
			return GateEvaluationHistory{}, err
		}
		if record != nil {
			history.Records = append(history.Records, *record)
		}
	}
	return history, nil
}

func decodeGateAudit(row model.TaskProgress, taskID string) (*GateEvaluationAudit, error) {
	var envelope struct {
		Kind   string          `json:"kind"`
		Record json.RawMessage `json:"record"`
	}
	if json.Unmarshal([]byte(row.Notes), &envelope) != nil || envelope.Kind != "gate_evaluation" {
		return nil, nil
	}
	raw := bytes.TrimSpace(envelope.Record)
	if len(raw) == 0 || raw[0] != '{' {
		return nil, fmt.Errorf("gate evaluation progress %s: record must be an object", row.ID)
	}
	var record executor.GateEvaluationRecord
	if err := json.Unmarshal(raw, &record); err != nil {
		return nil, fmt.Errorf("gate evaluation progress %s: %w", row.ID, err)
	}
	if record.TaskID != "" && record.TaskID != taskID {
		return nil, fmt.Errorf("gate evaluation progress %s: conflicting task_id", row.ID)
	}
	if record.SchemaVersion != 0 && record.SchemaVersion != 1 && record.SchemaVersion != executor.GateEvaluationSchemaVersion {
		return nil, fmt.Errorf("gate evaluation progress %s: unsupported schema_version %d", row.ID, record.SchemaVersion)
	}
	return &GateEvaluationAudit{GateEvaluationRecord: record, ProgressID: row.ID, LoggedAt: row.LoggedAt}, nil
}
