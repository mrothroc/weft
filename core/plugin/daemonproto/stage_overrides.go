package daemonproto

import (
	"encoding/json"

	"wefthq.dev/weft/core/executor"
)

const StageOverrideLabel = "weft.stage_overrides"

// StageOverrideProbe requests an explicit acknowledgement only for patched work.
func StageOverrideProbe(w *executor.WorkflowSpec) json.RawMessage {
	if !w.HasStageOverrides() {
		return nil
	}
	return json.RawMessage(`{"stage_overrides_version":1}`)
}

func DecodeStageOverrideProbe(raw json.RawMessage) (int, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return 0, nil
	}
	var p struct {
		Version json.RawMessage `json:"stage_overrides_version,omitempty"`
	}
	if err := DecodeClosed(raw, &p); err != nil {
		return 0, err
	}
	if p.Version == nil {
		return 0, nil
	}
	if string(p.Version) != "1" {
		return 0, Error(CodeInvalidParams, "unsupported stage override version")
	}
	return 1, nil
}
