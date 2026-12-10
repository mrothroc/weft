package daemonproto

import (
	"encoding/json"
)

const TaskAdhocContractVersion = 2

// TaskAdhocOperationVersion is the authenticated operation envelope version
// carried in task-adhoc params; it is independent of the task-adhoc contract
// version.
const TaskAdhocOperationVersion = 2
const (
	MethodTaskAdhocContract = "task_adhoc_contract"
	MethodTaskAdhocReserve  = "task_adhoc_reserve"
	MethodTaskAdhocApply    = "task_adhoc_apply"
	MethodTaskAdhocInspect  = "task_adhoc_inspect"
	MethodTaskAdhocRelease  = "task_adhoc_release"
)

type TaskAdhocContractResult struct {
	Version    int    `json:"version"`
	Supported  bool   `json:"supported"`
	StoreID    string `json:"store_id"`
	SourceRoot string `json:"source_root"`
}

// DecodeTaskAdhocContractResult refuses the obsolete four-field handshake.
// Use DecodeAdhocContractResult for the mandatory signed-reference contract.
func DecodeTaskAdhocContractResult(raw json.RawMessage) (TaskAdhocContractResult, error) {
	return TaskAdhocContractResult{}, AdhocReferenceFailure("adhoc_reference_required")
}
