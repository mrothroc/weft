package daemoncontract_test

import (
	"encoding/json"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/plugins/weft-local/pluginserver/internal/servertest"
)

func TestWorkerCompletionSummaryPublicRead(t *testing.T) {
	t.Parallel()
	h := servertest.NewWorkerHarness(t)
	registerTestWorker(h, t)
	taskID, lease := h.LeaseAndAckTask(t)
	servertest.MustResultBytes(t, h.Call("worker_progress", hostProgressParams{LeaseToken: lease.LeaseToken, Percentage: 10, Message: "go"}))
	var result executor.RunResult
	if err := json.Unmarshal([]byte(`{"success":true,"completion":{"gate_evaluations":2,"revisions":1,"scope":"current_run"}}`), &result); err != nil {
		t.Fatal(err)
	}
	servertest.MustResultBytes(t, h.Call("worker_complete", hostCompleteParams{LeaseToken: lease.LeaseToken, Result: result}))
	raw := servertest.MustResultBytes(t, doRequest(t, h.Writer, h.Reader, "tasks", "list_status_history", map[string]any{"task_id": taskID, "limit": 200}))
	var history struct {
		History []struct {
			Status string `json:"new_status"`
			Reason string `json:"change_reason"`
		}
	}
	if err := json.Unmarshal(raw, &history); err != nil {
		t.Fatal(err)
	}
	completed := 0
	for _, entry := range history.History {
		if entry.Status == "completed" {
			completed++
			if entry.Reason != "completed: 2 gate evaluations, 1 revisions (this run)" {
				t.Errorf("completion reason=%q", entry.Reason)
			}
		}
	}
	if completed != 1 {
		t.Fatalf("completion transitions=%d, history=%s", completed, raw)
	}
}
