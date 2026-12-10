package daemoncontract_test

import (
	"encoding/json"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

func TestRetiredDispatchMutationsRefuseBeforeTaskAccess(t *testing.T) {
	h := newDispatchMCPTestHarness(t)
	taskID := h.seedTask(t, "retired-guard", model.TaskStatusEscalated)
	for _, method := range []string{daemon.MethodTaskReopenForRedispatch, daemon.MethodTaskRestoreEscalated} {
		params := map[string]any{"task_id": taskID, "reason": "retry"}
		if method == daemon.MethodTaskReopenForRedispatch {
			params["claimant"] = hostproto.RedispatchClaimant
		}
		response := h.Call(method, params)
		if response.Error == nil || response.Error.Code != "METHOD_NOT_SUPPORTED" || response.Error.ErrorKind() != daemonproto.ErrorKindLifecycleRequired || response.Error.Details["replacement_method"] != daemonproto.MethodDispatchLifecycleApply {
			t.Errorf("retired %s did not refuse with replacement: %+v", method, response.Error)
		}
	}
	task, err := h.store.GetTask(t.Context(), taskID)
	if err != nil || task.Status != model.TaskStatusEscalated || task.ClaimedBy != "" {
		t.Fatalf("retired methods mutated task: %v", err)
	}
	// Strict malformed originals are refused before the retirement response too.
	response := h.Call(daemon.MethodTaskReopenForRedispatch, json.RawMessage(`{"task_id":"one","task_id":"two","reason":"retry","claimant":"daemon"}`))
	if response.Error == nil || response.Error.ErrorKind() != "strict_json_upgrade_required" {
		t.Fatal("retired mutation skipped original decoder")
	}
}
func TestTokenlessManagedBeginRefusesBeforeSessionCreation(t *testing.T) {
	t.Parallel()
	h := newLifecycleTestHarness(t)
	taskID := h.seedReleaseTask("tokenless-begin", "high")
	for _, source := range []string{"enqueue", "redispatch", "daemon.enqueue", "daemon.redispatch"} {
		response := h.Call(daemonproto.MethodWorkSessionBegin, daemonproto.WorkSessionBeginParams{TaskID: taskID, AgentID: "daemon:mcp", ExecutionSource: source, RepoRoot: h.root})
		if response.Error == nil || response.Error.Code != "METHOD_NOT_SUPPORTED" || response.Error.ErrorKind() != daemonproto.ErrorKindLifecycleRequired {
			t.Errorf("tokenless %s begin did not refuse: %+v", source, response.Error)
		}
	}
	var rows int
	if err := h.store.DB().QueryRow(`SELECT count(*) FROM work_sessions`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("tokenless begin created sessions: %d %v", rows, err)
	}
}
