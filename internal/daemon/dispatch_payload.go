package daemon

import (
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/provenance"
)

// MCP daemon-dispatch protocol method names. These extend the "daemon"
// component with the task hydration/lifecycle/prerequisite surface consumed by
// the host-process MCP DaemonTool enqueue/redispatch paths.
const (
	MethodHydrateTask             = "hydrate_task"
	MethodTaskGet                 = "task_get"
	MethodTaskProjectProcessName  = "task_project_process_name"
	MethodTaskReopenForRedispatch = daemonproto.MethodTaskReopenForRedispatch
	MethodTaskRestoreEscalated    = daemonproto.MethodTaskRestoreEscalated
	MethodTaskDispatchConfig      = "task_dispatch_config"
	MethodPrerequisiteCheck       = "prerequisite_check"
	MethodActiveProvenance        = "active_provenance"
	MethodTaskCreate              = "task_create"
)

type HydrateTaskParams struct {
	TaskID string `json:"task_id"`
}

type HydrateTaskResult struct {
	Quest *executor.Quest `json:"quest"`
}

type TaskGetParams struct {
	TaskID string `json:"task_id"`
}

type TaskCreateParams struct {
	ContainerID string `json:"container_id"`
	Title       string `json:"title"`
	Description string `json:"description,omitempty"`
	Priority    string `json:"priority,omitempty"`
}

type TaskCreateResult struct {
	TaskID string `json:"task_id"`
}

// DispatchTaskWire is the neutral wire representation of a task on the host↔plugin
// daemon-dispatch protocol. The plugin maps its own entity fields to these
// opaque identifiers; the host never interprets scope_id or container_id as
// SDLC release/project concepts.
type DispatchTaskWire struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Status      string `json:"status"`
	ContainerID string `json:"container_id"`
	ScopeID     string `json:"scope_id"`
}

type TaskGetResult struct {
	Found bool              `json:"found"`
	Task  *DispatchTaskWire `json:"task,omitempty"`
}

type TaskProjectProcessNameParams struct {
	TaskID string `json:"task_id"`
}

type TaskProjectProcessNameResult struct {
	ProcessName string `json:"process_name"`
}

type TaskReopenForRedispatchParams = daemonproto.TaskReopenForRedispatchParams
type TaskRestoreEscalatedParams = daemonproto.TaskRestoreEscalatedParams

type TaskDispatchConfigParams struct{}

type TaskDispatchConfigResult struct {
	EscalatedState             string `json:"escalated_state"`
	CompletionEvidenceQuestion string `json:"completion_evidence_question,omitempty"`
}

type PrerequisiteCheckParams struct {
	TaskID string `json:"task_id"`
	Force  bool   `json:"force"`
}

type PrimerRefWire struct {
	Type  string `json:"type"`
	State string `json:"state"`
}

type PrerequisiteCheckResult struct {
	MayBegin        bool            `json:"may_begin"`
	Reason          string          `json:"reason,omitempty"`
	RequiredPrimers []PrimerRefWire `json:"required_primers,omitempty"`
}

type ActiveProvenanceParams struct {
	RepoRoot string `json:"repo_root,omitempty"`
}

type ActiveProvenanceResult struct {
	PolicyOwner string                        `json:"policy_owner"`
	Statuses    []provenance.ProvenanceStatus `json:"statuses"`
}
