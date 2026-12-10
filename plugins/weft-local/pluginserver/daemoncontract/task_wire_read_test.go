package daemoncontract_test

import (
	"encoding/json"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/sdlc-contract/toolvocab"
)

func TestLocalTaskReadWire(t *testing.T) {
	const name, claimant = "Vocabulary readback", "vocabulary-agent"
	withServer(t, func(w *transport.Writer, r *transport.Reader) {
		project := resultObject(t, doRequest(t, w, r, "projects", "create", map[string]any{"name": "Vocabulary fixture"}))
		projectID := stringField(t, project, "id")
		id := createTask(t, w, r, projectID, name)
		requireNoError(t, doRequest(t, w, r, "tasks", "claim", map[string]any{"task_id": id, "agent_id": claimant}))
		get := doRequest(t, w, r, "tasks", "get", map[string]any{"task_id": id})
		list := doRequest(t, w, r, "tasks", "list", map[string]any{"project_id": projectID})
		requireNoError(t, get)
		requireNoError(t, list)
		calls := toolvocab.TaskReads{Get: get.Result, List: list.Result}
		keys, err := toolvocab.ObserveTaskReads(toolvocab.Local, calls, id, name, claimant)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("local wire keys: %+v", keys)
		capture, err := json.Marshal(struct {
			toolvocab.TaskReads
			TaskID   string `json:"task_id"`
			Name     string `json:"name"`
			Claimant string `json:"claimant"`
		}{calls, id, name, claimant})
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("TASK_READ_CAPTURE %s", capture)
	})
}

func TestBatchStatusWire(t *testing.T) {
	withServer(t, func(w *transport.Writer, r *transport.Reader) {
		project := resultObject(t, doRequest(t, w, r, "projects", "create", map[string]any{"name": "Vocabulary batch"}))
		projectID := stringField(t, project, "id")
		id := createTask(t, w, r, projectID, "Audit batch status")
		requireNoError(t, doRequest(t, w, r, "tasks", "claim", map[string]any{"task_id": id, "agent_id": "batch-agent"}))
		run := func(fields map[string]any) transport.Response {
			return doRequest(t, w, r, "tasks", "batch", map[string]any{
				"filter": map[string]any{"project_id": projectID}, "update_fields": fields,
			})
		}
		refused := run(map[string]any{"status": "in_progress", "needs_design": true})
		if refused.Error == nil || !strings.Contains(refused.Error.Message, "conflicts with lifecycle shortcut") {
			t.Fatalf("wanted a named batch status conflict, got %+v", refused)
		}
		t.Logf("batch refusal: %s: %s", refused.Error.Code, refused.Error.Message)
		accepted := run(map[string]any{"status": "in_progress"})
		requireNoError(t, accepted)
		get := resultObject(t, doRequest(t, w, r, "tasks", "get", map[string]any{"task_id": id}))
		if got := stringField(t, get, "status"); got != "in_progress" {
			t.Fatalf("read after batch status = %q", got)
		}
		history := doRequest(t, w, r, "tasks", "list_status_history", map[string]any{"task_id": id})
		requireNoError(t, history)
		if !strings.Contains(string(history.Result), "batch status transition") || !strings.Contains(string(history.Result), "in_progress") {
			t.Fatalf("batch audit entry missing: %s", history.Result)
		}
		t.Logf("accepted batch: %s, audit: %s", accepted.Result, history.Result)
	})
}
