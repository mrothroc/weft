package daemonproto

import "encoding/json"

// RedispatchClaimant identifies a reservation awaiting adoption by its worker.
const RedispatchClaimant = "daemon:redispatch"

const (
	MethodTaskReopenForRedispatch = "task_reopen_for_redispatch"
	MethodTaskRestoreEscalated    = "task_restore_escalated"
)

type TaskReopenForRedispatchParams struct {
	TaskID   string `json:"task_id"`
	Reason   string `json:"reason"`
	Claimant string `json:"claimant"`
}

type TaskRestoreEscalatedParams struct {
	TaskID string `json:"task_id"`
	Reason string `json:"reason"`
}

// DecodeRetiredDispatchParams checks the original payload before refusing a
// retired dispatch mutation. Strict JSON and required identifiers take precedence.
func DecodeRetiredDispatchParams(method string, raw json.RawMessage) error {
	switch method {
	case MethodTaskReopenForRedispatch:
		var p TaskReopenForRedispatchParams
		if err := DecodeParams(raw, &p, "worker"); err != nil {
			return err
		}
		if p.TaskID == "" {
			return Error(CodeInvalidParams, "task_reopen_for_redispatch requires task_id")
		}
		if p.Claimant == "" {
			return Error(CodeInvalidParams, "task_reopen_for_redispatch requires claimant")
		}
	case MethodTaskRestoreEscalated:
		var p TaskRestoreEscalatedParams
		if err := DecodeParams(raw, &p, "worker"); err != nil {
			return err
		}
		if p.TaskID == "" {
			return Error(CodeInvalidParams, "task_restore_escalated requires task_id")
		}
	default:
		return Error(CodeInvalidParams, "unknown retired dispatch method")
	}
	return RetiredDispatchMutation()
}

// RetiredDispatchMutation preserves the receipt-required dispatch refusal envelope.
func RetiredDispatchMutation() error {
	pe := ErrorWithKind("METHOD_NOT_SUPPORTED", "dispatch lifecycle receipts are required", ErrorKindLifecycleRequired)
	pe.Details["replacement_method"] = MethodDispatchLifecycleApply
	return pe
}
