package daemonproto

import (
	"encoding/json"
	"fmt"
	"strings"
)

const (
	MethodWorkerWorkflowState    = "worker_workflow_state"
	MethodLifecycleWorkflowState = "lifecycle_workflow_state"
)

// WorkerWorkflowStateParams addresses an entered state by lease token.
type WorkerWorkflowStateParams struct {
	// From is required; empty identifies the initial entry of a run.
	From       string `json:"from"`
	LeaseToken string `json:"lease_token"`
	State      string `json:"state"`
}

// LifecycleWorkflowStateParams addresses an entered state by opaque identifier.
type LifecycleWorkflowStateParams struct {
	// From is required; empty identifies the initial entry of a run.
	From  string `json:"from"`
	ID    string `json:"id"`
	State string `json:"state"`
}

// WorkflowStateResult echoes the state only after authoritative acceptance.
type WorkflowStateResult struct {
	State string `json:"state"`
}

// ValidateWorkflowStateEcho rejects empty or mismatched acknowledgments.
func ValidateWorkflowStateEcho(state string, result WorkflowStateResult) error {
	if state == "" || result.State != state {
		return fmt.Errorf("workflow state acknowledgment mismatch: sent %q, received %q", state, result.State)
	}
	return nil
}

// RequireWorkflowStateFrom preserves the distinction between an explicit empty
// run-start state and absent/null traversal evidence at every wire ingress.
func RequireWorkflowStateFrom(present bool) error {
	if !present {
		return Error(CodeInvalidParams, "workflow state requires from (empty only for run start)")
	}
	return nil
}

// RequireWorkflowStateFromParams inspects traversal presence at a dotted field
// path. A nonempty commandKind applies the rule only to that parent object's
// matching kind. Malformed JSON and nonobject parents remain the operation
// decoder's responsibility; this pre-check never accepts a request on its own.
func RequireWorkflowStateFromParams(params json.RawMessage, fromPath, commandKind string) error {
	var fields map[string]any
	if err := json.Unmarshal(params, &fields); err != nil {
		return nil
	}
	path := strings.Split(fromPath, ".")
	for _, key := range path[:len(path)-1] {
		nested, ok := fields[key].(map[string]any)
		if !ok {
			return nil
		}
		fields = nested
	}
	if commandKind != "" && fields["kind"] != commandKind {
		return nil
	}
	return RequireWorkflowStateFrom(fields[path[len(path)-1]] != nil)
}
