package runtimegates

import (
	coreworker "wefthq.dev/weft/core/worker"
)

// extractGateInput reads the workspace root and (when available) task
// acceptance criteria out of a gate.StageOutput.Data payload. It
// supports the legacy string-only payload for back-compat and the
// richer core/worker.WorkflowGateInput struct (and pointer form).
//
// Unrecognized payloads return ("", "", false) so callers can decide
// whether to error out or fall through.
func extractGateInput(data any) (root, acceptanceCriteria string, ok bool) {
	switch v := data.(type) {
	case nil:
		return "", "", false
	case string:
		return v, "", v != ""
	case coreworker.WorkflowGateInput:
		return v.Root, v.Acceptance, v.Root != ""
	case *coreworker.WorkflowGateInput:
		if v == nil {
			return "", "", false
		}
		return v.Root, v.Acceptance, v.Root != ""
	default:
		return "", "", false
	}
}

// extractTaskIdentity reads the task ID and title out of a
// gate.StageOutput.Data payload. Used by the acceptance_check gate
// runner to populate StochasticInput and telemetry fields. Returns
// empty strings for unrecognized payloads or when the fields are not
// populated on the WorkflowGateInput (e.g., legacy string root).
func extractTaskIdentity(data any) (taskID, taskTitle string) {
	switch v := data.(type) {
	case coreworker.WorkflowGateInput:
		return v.TaskID, v.Title
	case *coreworker.WorkflowGateInput:
		if v == nil {
			return "", ""
		}
		return v.TaskID, v.Title
	default:
		return "", ""
	}
}
