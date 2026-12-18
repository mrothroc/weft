package daemonproto

import (
	"bytes"
	"encoding/json"
	"errors"
)

func DecodeSchedulerGateEvaluationParams(raw json.RawMessage) (SchedulerGateEvaluationParams, error) {
	if err := rejectNullSchedulerDisputeAcknowledgements(raw); err != nil {
		return SchedulerGateEvaluationParams{}, LifecycleInvalid("dispute_acknowledgements")
	}
	return DecodeLifecycle[SchedulerGateEvaluationParams](raw, func(value any) (bool, bool) {
		p, ok := value.(SchedulerGateEvaluationParams)
		if !ok {
			return false, true
		}
		if p.Record.ValidateDisputeAcknowledgements() != nil {
			return false, true
		}
		return schedulerLifecycleValid(value)
	})
}

func rejectNullSchedulerDisputeAcknowledgements(raw json.RawMessage) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return nil
	}
	var top struct {
		Record json.RawMessage `json:"record"`
	}
	if json.Unmarshal(trimmed, &top) != nil || len(top.Record) == 0 {
		return nil
	}
	var record map[string]json.RawMessage
	if json.Unmarshal(top.Record, &record) != nil {
		return nil
	}
	if value, ok := record["dispute_acknowledgements"]; ok && string(bytes.TrimSpace(value)) == "null" {
		return errors.New("dispute_acknowledgements must be an array")
	}
	return nil
}
