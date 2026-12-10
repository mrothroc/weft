package daemoncontract_test

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/plugins/weft-local/pluginserver/internal/servertest"
)

func TestWorkerGateEvaluationPublicRead(t *testing.T) {
	t.Parallel()
	h := servertest.NewWorkerHarness(t)
	project := resultObject(t, doRequest(t, h.Writer, h.Reader, "projects", "create", map[string]any{"name": "audit read"}))
	create := func() string {
		t.Helper()
		task := resultObject(t, doRequest(t, h.Writer, h.Reader, "tasks", "create", map[string]any{"project_id": stringField(t, project, "id"), "name": "audit task"}))
		return stringField(t, task, "id")
	}
	taskID := create()
	servertest.MustResultBytes(t, h.Call("worker_register", hostRegisterParams{Identity: coreworker.WorkerIdentity{WorkerID: servertest.WorkerID, Engines: []string{"codex"}, MaxParallel: 1}}))
	servertest.MustResultBytes(t, doRequest(t, h.Writer, h.Reader, "tasks", "claim", map[string]any{"task_id": taskID, "agent_id": servertest.WorkerID}))
	before := time.Now().UTC()
	records := []executor.GateEvaluationRecord{}
	for i, outcome := range []string{"passed", "rejected", "unavailable", "error"} {
		rec := executor.GateEvaluationRecord{SchemaVersion: 1, EvaluationID: outcome, TaskID: taskID, Engine: "codex", Model: "model-a", GateName: "verification", Outcome: outcome, Attempt: i + 1, Passed: outcome == "passed", FromState: "working", ToState: "done"}
		if outcome == "unavailable" {
			rec.UnavailabilityClass = "unresolved"
			rec.PolicyAction = "escalate"
			rec.UnavailableReason = "not_registered"
			rec.Diagnostic = "gate missing"
		}
		if outcome == "rejected" {
			rec.Violations = []gate.Violation{{Description: "broken test"}}
		}
		if outcome == "error" {
			rec.Diagnostic = "script_path required"
			rec.ErrorClass = "malformed_evidence"
			encoded, _ := json.Marshal(rec)
			var wire map[string]any
			_ = json.Unmarshal(encoded, &wire)
			wire["error_class"] = "malformed_evidence"
			servertest.MustResultBytes(t, h.Call("worker_gate_evaluation", map[string]any{"record": wire}))
		} else {
			servertest.MustResultBytes(t, h.Call("worker_gate_evaluation", hostGateEvaluationParams{Record: rec}))
		}
		records = append(records, rec)
	}
	after := time.Now().UTC()
	read := func(id string) json.RawMessage {
		t.Helper()
		direct := servertest.MustResultBytes(t, doRequest(t, h.Writer, h.Reader, "tasks", "list_gate_evaluations", map[string]any{"task_id": id}))
		viaTools := servertest.MustResultBytes(t, doRequest(t, h.Writer, h.Reader, "tools", "handle", map[string]any{"tool": "tasks", "arguments": map[string]any{"action": "list_gate_evaluations", "task_id": id}}))
		if !bytes.Equal(direct, viaTools) {
			t.Fatalf("routes differ:\n%s\n%s", direct, viaTools)
		}
		return direct
	}
	raw := read(taskID)
	var public struct {
		Rows []map[string]any `json:"gate_evaluations"`
	}
	if err := json.Unmarshal(raw, &public); err != nil {
		t.Fatal(err)
	}
	if len(public.Rows) != 4 || public.Rows[3]["error_class"] != "malformed_evidence" || public.Rows[3]["diagnostic"] != "script_path required" {
		t.Fatalf("error fields lost: %s", raw)
	}
	if !bytes.Equal(raw, read(taskID)) {
		t.Fatal("read changed audit history")
	}
	var got struct {
		Status     string `json:"status"`
		TotalCount int    `json:"total_count"`
		Rows       []struct {
			executor.GateEvaluationRecord
			ProgressID string `json:"progress_id"`
			LoggedAt   string `json:"logged_at"`
		} `json:"gate_evaluations"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got.Status != "ok" || got.TotalCount != len(records) || len(got.Rows) != len(records) {
		t.Fatalf("history = %s", raw)
	}
	ids := map[string]bool{}
	for i, row := range got.Rows {
		if !reflect.DeepEqual(row.GateEvaluationRecord, records[i]) {
			t.Errorf("record %d = %+v, want %+v", i, row.GateEvaluationRecord, records[i])
		}
		if row.ProgressID == "" || ids[row.ProgressID] {
			t.Errorf("invalid receipt id %q", row.ProgressID)
		}
		ids[row.ProgressID] = true
		stamp, err := time.Parse(time.RFC3339Nano, row.LoggedAt)
		if err != nil || stamp.Before(before) || stamp.After(after) || len(row.LoggedAt) != 30 {
			t.Errorf("receipt timestamp %q: %v", row.LoggedAt, err)
		}
	}
	if err := json.Unmarshal(read(create()), &got); err != nil {
		t.Fatal(err)
	}
	if got.Status != "empty" || got.TotalCount != 0 || got.Rows == nil || len(got.Rows) != 0 {
		t.Fatalf("empty = %+v", got)
	}
}
