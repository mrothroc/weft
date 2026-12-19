package queuepayloadspec

import (
	"encoding/json"
	"errors"
	"strings"
	"wefthq.dev/weft/core/executor"
)

// Spec is the executor-facing queue payload. Its JSON tags ARE the on-disk
// task_queue.task_spec envelope, so the same type both describes the adapter's
// input and serializes to the storage column (no separate envelope struct —
// the JSON keys task_spec/required_engine/contract/workflow must stay frozen
// for on-disk compatibility).
type Spec struct {
	TaskSpec       json.RawMessage        `json:"task_spec"`
	RequiredEngine string                 `json:"required_engine,omitempty"`
	Contract       executor.TaskContract  `json:"contract"`
	Workflow       *executor.WorkflowSpec `json:"workflow,omitempty"`
}

// EncodeQueuePayload preserves the on-disk task_queue.task_spec envelope.
func Encode(spec Spec) (json.RawMessage, error) {
	raw, err := json.Marshal(spec)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(raw), nil
}

// Validate checks the same typed envelope before an acquisition is committed.
// Older minimal envelopes may omit task_spec and contract, but never an engine.
func Validate(raw json.RawMessage) error {
	_, err := DecodeValidated(raw)
	return err
}

// DecodeValidated returns the same typed envelope used for admission validation.
// Callers must match its RequiredEngine rather than a second JSON interpretation.
func DecodeValidated(raw json.RawMessage) (Spec, error) {
	var spec Spec
	if err := json.Unmarshal(raw, &spec); err != nil {
		return Spec{}, err
	}
	if strings.TrimSpace(spec.RequiredEngine) == "" {
		return Spec{}, errors.New("queue payload requires an engine")
	}
	if len(spec.TaskSpec) > 0 && string(spec.TaskSpec) != "null" && !json.Valid(spec.TaskSpec) {
		return Spec{}, errors.New("invalid task input")
	}
	if spec.Workflow.HasStageOverrides() || spec.Contract.ExecutionSettingsVersion == executor.StageOverridesVersion {
		if _, err := executor.CheckLeaseExecution(executor.TaskLease{Run: executor.RunBinding{Placement: "pool"}, Workflow: spec.Workflow, Contract: spec.Contract}); err != nil {
			return Spec{}, err
		}
	}
	return spec, nil
}
