package daemoncontract_test

import (
	"testing"

	"wefthq.dev/weft/internal/daemon"
)

func TestDispatchMCPContract_ParamAndResultShapes(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		v    any
		want []string
	}{
		{"hydrate_params", daemon.HydrateTaskParams{TaskID: "t1"}, []string{"task_id"}},
		{"hydrate_result", daemon.HydrateTaskResult{}, []string{"quest"}},
		{"task_get_params", daemon.TaskGetParams{TaskID: "t1"}, []string{"task_id"}},
		{"task_get_found_result", daemon.TaskGetResult{Found: true, Task: &daemon.DispatchTaskWire{}}, []string{"found", "task"}},
		{"task_get_not_found_result", daemon.TaskGetResult{Found: false}, []string{"found"}},
		{"task_create_params", daemon.TaskCreateParams{ContainerID: "p1", Title: "t", Description: "d", Priority: "medium"}, []string{"container_id", "title", "description", "priority"}},
		{"task_create_result", daemon.TaskCreateResult{TaskID: "t1"}, []string{"task_id"}},
		{"dispatch_task", daemon.DispatchTaskWire{ID: "t1", Title: "t", Status: "todo", ContainerID: "p1", ScopeID: "r1"}, []string{"id", "title", "status", "container_id", "scope_id"}},
		{"project_process_params", daemon.TaskProjectProcessNameParams{TaskID: "t1"}, []string{"task_id"}},
		{"project_process_result", daemon.TaskProjectProcessNameResult{ProcessName: "sdlc"}, []string{"process_name"}},
		{"reopen_params", daemon.TaskReopenForRedispatchParams{TaskID: "t1", Reason: "r", Claimant: "daemon"}, []string{"task_id", "reason", "claimant"}},
		{"restore_params", daemon.TaskRestoreEscalatedParams{TaskID: "t1", Reason: "r"}, []string{"task_id", "reason"}},
		{"dispatch_config_params", daemon.TaskDispatchConfigParams{}, []string{}},
		{"dispatch_config_result", daemon.TaskDispatchConfigResult{EscalatedState: "escalated"}, []string{"escalated_state"}},
		{"prereq_params", daemon.PrerequisiteCheckParams{TaskID: "t1", Force: true}, []string{"task_id", "force"}},
		{"prereq_result", daemon.PrerequisiteCheckResult{
			MayBegin:        false,
			Reason:          "needs design",
			RequiredPrimers: []daemon.PrimerRefWire{{Type: "design", State: "approved"}},
		}, []string{"may_begin", "reason", "required_primers"}},
		{"primer_ref", daemon.PrimerRefWire{Type: "design", State: "approved"}, []string{"type", "state"}},
		{"active_provenance_params", daemon.ActiveProvenanceParams{RepoRoot: "/repo"}, []string{"repo_root"}},
		{"active_provenance_result", daemon.ActiveProvenanceResult{PolicyOwner: "weft-local"}, []string{"policy_owner", "statuses"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assertKeys(t, jsonKeys(t, tc.v), tc.want)
		})
	}
}

func TestDispatchMCPContract_WorkSessionBeginOldShapeByteIdentical(t *testing.T) {
	t.Parallel()
	type legacyWorkSessionBeginParams struct {
		TaskID       string `json:"task_id"`
		ExecutorName string `json:"executor_name"`
		RepoRoot     string `json:"repo_root"`
	}

	current := mustMarshal(t, hostWorkSessionBeginParams{
		TaskID:       "t1",
		ExecutorName: "claude",
		RepoRoot:     "/repo",
	})
	legacy := mustMarshal(t, legacyWorkSessionBeginParams{
		TaskID:       "t1",
		ExecutorName: "claude",
		RepoRoot:     "/repo",
	})
	if current != legacy {
		t.Fatalf("old work_session_begin shape changed: current=%s legacy=%s", current, legacy)
	}
}

func TestDispatchMCPContract_WorkSessionBeginExtendedShape(t *testing.T) {
	t.Parallel()
	assertKeys(t, jsonKeys(t, hostWorkSessionBeginParams{
		TaskID:          "t1",
		ExecutorName:    "claude",
		RepoRoot:        "/repo",
		AgentID:         "daemon:enqueue",
		ExecutionSource: "daemon.enqueue",
		ReleaseID:       "r1",
		Metadata:        map[string]string{"session": "s"},
	}), []string{
		"task_id", "executor_name", "repo_root", "agent_id",
		"execution_source", "release_id", "metadata",
	})
}
