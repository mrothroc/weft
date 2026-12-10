package weftlocal

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

type gateEvaluationReadStore struct {
	storage.Store
	rows []model.TaskProgress
	err  error
}

func (s *gateEvaluationReadStore) Close() error { return nil }
func (s *gateEvaluationReadStore) GetTask(_ context.Context, id string) (*model.Task, error) {
	if id != "task" {
		return nil, fmt.Errorf("%w: task %s", model.ErrNotFound, id)
	}
	return &model.Task{ID: id}, nil
}
func (s *gateEvaluationReadStore) ListTaskProgress(_ context.Context, f storage.TaskProgressFilter) ([]model.TaskProgress, error) {
	if f.TaskID != "task" || f.Limit != 0 || f.Offset != 0 {
		return nil, errors.New("incorrect read filter")
	}
	return s.rows, s.err
}

func TestTasksListGateEvaluations(t *testing.T) {
	stamp := time.Date(2026, 10, 1, 2, 3, 4, 0, time.UTC)
	store := &gateEvaluationReadStore{rows: []model.TaskProgress{
		{Notes: "working"},
		{ID: "a", LoggedAt: stamp, Notes: `{"kind":"gate_evaluation","record":{"schema_version":1,"task_id":"task","engine":"codex","model":"a","gate_name":"check","outcome":"unavailable","unavailability_class":"unavailable","attempt":3}}`},
		{Notes: `{"kind":"receipt"}`},
		{ID: "b", LoggedAt: stamp, Notes: `{"kind":"gate_evaluation","record":{"gate_name":"second","outcome":"error","error_class":"malformed_evidence","diagnostic":"script_path required","passed":false}}`},
	}}
	p, err := New("", WithStore(store))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	read := func(args map[string]any) map[string]any {
		t.Helper()
		args["action"] = "list_gate_evaluations"
		raw, err := p.HandleRequest(context.Background(), "tasks", mustMarshal(t, args))
		if err != nil {
			t.Fatalf("read gate evaluations: %v", err)
		}
		var got map[string]any
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	got := read(map[string]any{"id": "task", "limit": 1})
	if got["status"] != "ok" || got["task_id"] != "task" || got["success"] != true || got["count"] != float64(1) || got["total_count"] != float64(2) {
		t.Fatalf("page: %#v", got)
	}
	rec := got["gate_evaluations"].([]any)[0].(map[string]any)
	for key, want := range map[string]any{"progress_id": "a", "engine": "codex", "model": "a", "gate_name": "check", "outcome": "unavailable", "unavailability_class": "unavailable", "attempt": float64(3), "logged_at": timefmt.Format(stamp)} {
		if rec[key] != want {
			t.Errorf("%s = %v, want %v", key, rec[key], want)
		}
	}
	if got["pagination"].(map[string]any)["has_more"] != true {
		t.Fatalf("first page: %#v", got)
	}
	got = read(map[string]any{"task_id": "task", "limit": 1, "offset": 1})
	if got["gate_evaluations"].([]any)[0].(map[string]any)["progress_id"] != "b" || got["pagination"].(map[string]any)["has_more"] != false {
		t.Fatalf("second page: %#v", got)
	}
	rec = got["gate_evaluations"].([]any)[0].(map[string]any)
	if rec["outcome"] != "error" || rec["error_class"] != "malformed_evidence" || rec["diagnostic"] != "script_path required" || rec["passed"] != false {
		t.Fatalf("error fields lost: %v", rec)
	}
	got = read(map[string]any{"task_id": "task", "offset": 20})
	if got["status"] != "ok" || len(got["gate_evaluations"].([]any)) != 0 || got["pagination"].(map[string]any)["limit"] != float64(50) {
		t.Fatalf("past end: %#v", got)
	}
	got = read(map[string]any{"task_id": "task", "limit": 500})
	if got["pagination"].(map[string]any)["limit"] != float64(200) {
		t.Fatalf("cap: %#v", got)
	}
	store.rows = nil
	got = read(map[string]any{"task_id": "task"})
	if got["status"] != "empty" || got["total_count"] != float64(0) || len(got["gate_evaluations"].([]any)) != 0 {
		t.Fatalf("empty: %#v", got)
	}
	_, err = p.HandleRequest(context.Background(), "tasks", mustMarshal(t, map[string]any{"action": "list_gate_evaluations", "task_id": "doesnotexist"}))
	var protocolErr *ProtocolError
	if !errors.As(err, &protocolErr) || protocolErr.Code != "NOT_FOUND" || protocolErr.Message != "task doesnotexist not found" {
		t.Fatalf("missing task: err=%v", err)
	}
	store.err = errors.New("read failed")
	if _, err := p.HandleRequest(context.Background(), "tasks", mustMarshal(t, map[string]any{"action": "list_gate_evaluations", "task_id": "task"})); err == nil {
		t.Fatal("read failure returned success")
	}
	deps := service.DepsFromFullStore(store)
	deps.Audit.Progress = nil
	p.services.entity.Tasks = service.NewTaskService(deps)
	got = read(map[string]any{"task_id": "task"})
	if got["status"] != "recording_unavailable" || got["reason"] != "audit_progress_not_configured" || got["total_count"] != nil || got["pagination"] != nil || len(got["gate_evaluations"].([]any)) != 0 {
		t.Fatalf("unconfigured: %#v", got)
	}
	for _, args := range []map[string]any{{"action": "list_gate_evaluations"}, {"action": "list_gate_evaluations", "task_id": "task", "offset": -1}} {
		if _, err := p.HandleRequest(context.Background(), "tasks", mustMarshal(t, args)); err == nil {
			t.Fatalf("invalid request accepted: %v", args)
		}
	}
}
