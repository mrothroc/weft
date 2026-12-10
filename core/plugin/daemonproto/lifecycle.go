package daemonproto

import "time"

// Task-id-keyed lifecycle protocol method names. DISTINCT from the
// lease-token-keyed scheduler_* methods — e.g. scheduler_fail is lease-token
// keyed, task_fail is task-id keyed. Served by the plugin's
// bridge_daemon_lifecycle.go handlers (which route every transition through
// the gate-enforcing TaskService); driven by the host's
// pluginLifecycleBackend.
const (
	MethodTaskReleaseClaim     = "task_release_claim"
	MethodTaskComplete         = "task_complete"
	MethodTaskFail             = "task_fail"
	MethodTaskPause            = "task_pause"
	MethodTaskLogProgress      = "task_log_progress"
	MethodTaskCreateEscalation = "task_create_escalation"
	MethodTaskListTimedOut     = "task_list_timed_out"
	MethodWorkSessionBegin     = "work_session_begin"
	MethodWorkSessionEnd       = "work_session_end"
)

// TaskIDParams is the request shape for the task-id-keyed methods that carry
// only the id (task_release_claim, task_pause).
type TaskIDParams struct {
	TaskID string `json:"task_id"`
}

// TaskCompleteParams is the task_complete request.
type TaskCompleteParams struct {
	TaskID  string `json:"task_id"`
	Summary string `json:"summary"`
}

// TaskFailParams is the task_fail request.
type TaskFailParams struct {
	TaskID string `json:"task_id"`
	Reason string `json:"reason"`
}

// TaskLogProgressParams is the task_log_progress request.
type TaskLogProgressParams struct {
	TaskID     string `json:"task_id"`
	Percentage int    `json:"percentage"`
	Notes      string `json:"notes"`
}

// TaskCreateEscalationParams is the task_create_escalation request.
type TaskCreateEscalationParams struct {
	TaskID         string            `json:"task_id"`
	Question       string            `json:"question"`
	Options        []string          `json:"options"`
	ExecutorName   string            `json:"executor_name"`
	Metadata       map[string]string `json:"metadata"`
	ContextSummary string            `json:"context_summary"`
	WorktreePath   string            `json:"worktree_path"`
}

// TaskListTimedOutParams is the task_list_timed_out request.
type TaskListTimedOutParams struct {
	ClaimedBefore time.Time `json:"claimed_before"`
}

// TaskListTimedOutResult is the task_list_timed_out response.
type TaskListTimedOutResult struct {
	TaskIDs []string `json:"task_ids"`
}

// WorkSessionBeginParams is the work_session_begin request. The original
// worker fields (task_id/executor_name/repo_root) remain backward-compatible.
// The optional fields identify ordinary sessions with an explicit agent.
type WorkSessionBeginParams struct {
	TaskID          string            `json:"task_id"`
	ExecutorName    string            `json:"executor_name"`
	RepoRoot        string            `json:"repo_root"`
	AgentID         string            `json:"agent_id,omitempty"`
	ExecutionSource string            `json:"execution_source,omitempty"`
	ReleaseID       string            `json:"release_id,omitempty"`
	Metadata        map[string]string `json:"metadata,omitempty"`
}

// WorkSessionBeginResult is the work_session_begin response. Resumed reports
// whether the provider reused a session. Nil means the provider did not report
// provenance, while false means this begin created the session.
type WorkSessionBeginResult struct {
	SessionID string `json:"session_id"`
	Resumed   *bool  `json:"resumed,omitempty"`
}

// WorkSessionEndParams is the work_session_end request.
type WorkSessionEndParams struct {
	SessionID string `json:"session_id"`
	Status    string `json:"status"`
}
