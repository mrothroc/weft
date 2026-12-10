package daemonproto

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"time"

	"wefthq.dev/weft/core/process"
)

const MethodTaskRangePosition = "task_range_position"
const TaskRangePositionVersion = 1

type TaskRangePositionParams struct {
	Version int    `json:"version"`
	TaskID  string `json:"task_id"`
}

// TaskRangePosition is a consistent provider snapshot, not permission to mutate.
type TaskRangePosition struct {
	Version               int       `json:"version"`
	TaskID                string    `json:"task_id"`
	StoreID               string    `json:"store_id"`
	Status                string    `json:"status"`
	RecordedState         *string   `json:"recorded_state,omitempty"`
	ReceiptID             string    `json:"receipt_id,omitempty"`
	Claimant              string    `json:"claimant,omitempty"`
	UpdatedAt             time.Time `json:"updated_at"`
	ProcessName           string    `json:"process_name"`
	DefinitionFingerprint string    `json:"definition_fingerprint"`
}
type TaskRangePrecondition struct {
	Entry    string            `json:"entry"`
	Position TaskRangePosition `json:"position"`
}

func DecodeTaskRangePositionParams(raw json.RawMessage) (TaskRangePositionParams, error) {
	var p TaskRangePositionParams
	if err := DecodeClosed(raw, &p); err != nil {
		return p, err
	}
	if p.Version != TaskRangePositionVersion || p.TaskID == "" {
		return p, Error(CodeInvalidParams, "task_range_position requires v1 and task_id")
	}
	return p, nil
}
func DecodeTaskRangePositionResult(raw json.RawMessage) (TaskRangePosition, error) {
	var p TaskRangePosition
	if err := DecodeClosed(raw, &p); err != nil {
		return p, err
	}
	if err := p.Validate(); err != nil {
		return p, err
	}
	return p, nil
}
func (p TaskRangePosition) Validate() error {
	if p.Version != TaskRangePositionVersion || p.TaskID == "" || p.Status == "" || p.StoreID == "" || p.UpdatedAt.IsZero() || p.ProcessName == "" || p.DefinitionFingerprint == "" || ((p.RecordedState != nil) != (p.ReceiptID != "")) || (p.RecordedState != nil && *p.RecordedState == "") {
		return Error(CodeInvalidParams, "incomplete task range position v1")
	}
	return nil
}

// WorkflowDefinitionFingerprint compares parsed definitions across the provider boundary.
// Exact source bytes remain separately frozen in the host admission.
func WorkflowDefinitionFingerprint(def *process.ProcessDefinition) (string, error) {
	if def == nil {
		return "", fmt.Errorf("workflow definition required")
	}
	raw, err := json.Marshal(def)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}
