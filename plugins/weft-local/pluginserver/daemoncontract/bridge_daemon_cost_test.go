package daemoncontract_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite/sqlitetest"
	"wefthq.dev/weft/plugins/weft-local/pluginserver"
	"wefthq.dev/weft/plugins/weft-local/pluginserver/internal/servertest"
)

type costTestHarness struct {
	daemonStdioSession
}

func newCostTestHarness(t *testing.T) *costTestHarness {
	t.Helper()
	return &costTestHarness{
		daemonStdioSession: startDaemonStdioSession(t, func(r *pluginserver.Registry, p *weftlocal.Plugin) ([]string, error) {
			return pluginserver.RegisterDaemonCostHandlers(r, p), nil
		}),
	}
}

func TestDaemonCost_SummaryByExecutor(t *testing.T) {
	t.Parallel()
	h := newCostTestHarness(t)
	now := time.Now().UTC()
	taskID := h.seedCostTask(t, "Cost Project", "Cost Release")
	insertPluginCostRecord(t, h, "cost-1", taskID, "claude", 100, 20, 1.25, now.Add(-30*time.Minute))

	resp := h.Call(hostproto.MethodCostsSummary, hostproto.CostsSummaryParams{
		GroupBy:        "executor",
		SinceUnixNanos: now.Add(-1 * time.Hour).UnixNano(),
	})
	servertest.AssertNoProtocolError(t, resp)

	var result hostproto.CostsSummaryResult
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		t.Fatalf("unmarshal result: %v", err)
	}
	if result.GroupBy != "executor" {
		t.Fatalf("GroupBy = %q, want executor", result.GroupBy)
	}
	if len(result.Executors) != 1 {
		t.Fatalf("executors len = %d, want 1", len(result.Executors))
	}
	if result.Executors[0].ExecutorName != "claude" || result.Executors[0].TotalAmount != 1.25 {
		t.Fatalf("executor summary = %+v, want claude total 1.25", result.Executors[0])
	}
	if result.Total == nil || result.Total.SessionCount != 1 || result.Total.TotalAmount != 1.25 {
		t.Fatalf("total = %+v, want one session / 1.25", result.Total)
	}
}

func TestDaemonCost_SummaryByGroupFiltersToGroupID(t *testing.T) {
	t.Parallel()
	h := newCostTestHarness(t)
	now := time.Now().UTC()

	project, err := h.projSvc.Create(context.Background(), model.CreateProject{Name: "Group Filter Project"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	relA, err := h.relSvc.Create(context.Background(), model.CreateRelease{ProjectID: project.ID, Name: "Release A", Status: "in_progress"})
	if err != nil {
		t.Fatalf("CreateRelease A: %v", err)
	}
	relB, err := h.relSvc.Create(context.Background(), model.CreateRelease{ProjectID: project.ID, Name: "Release B", Status: "in_progress"})
	if err != nil {
		t.Fatalf("CreateRelease B: %v", err)
	}
	taskA, err := h.taskSvc.Create(context.Background(), model.CreateTask{ProjectID: project.ID, ReleaseID: relA.ID, Title: "Task A"}, activeReleaseFixtureApproval("in_progress"))
	if err != nil {
		t.Fatalf("CreateTask A: %v", err)
	}
	taskB, err := h.taskSvc.Create(context.Background(), model.CreateTask{ProjectID: project.ID, ReleaseID: relB.ID, Title: "Task B"}, activeReleaseFixtureApproval("in_progress"))
	if err != nil {
		t.Fatalf("CreateTask B: %v", err)
	}
	insertPluginCostRecord(t, h, "cost-a", taskA.ID, "claude", 100, 20, 1.25, now.Add(-30*time.Minute))
	insertPluginCostRecord(t, h, "cost-b", taskB.ID, "claude", 400, 80, 9.75, now.Add(-20*time.Minute))

	// Filter the release grouping to release B only via the new group_id wire field.
	resp := h.Call(hostproto.MethodCostsSummary, hostproto.CostsSummaryParams{
		GroupBy:        "release",
		GroupID:        relB.ID,
		SinceUnixNanos: now.Add(-1 * time.Hour).UnixNano(),
	})
	servertest.AssertNoProtocolError(t, resp)

	var result hostproto.CostsSummaryResult
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		t.Fatalf("unmarshal result: %v", err)
	}
	if len(result.Groups) != 1 {
		t.Fatalf("groups len = %d, want 1 (filtered to release B); got %+v", len(result.Groups), result.Groups)
	}
	if result.Groups[0].GroupID != relB.ID {
		t.Fatalf("group id = %q, want release B %q", result.Groups[0].GroupID, relB.ID)
	}
	if result.Groups[0].SessionCount != 1 || result.Groups[0].TotalAmount != 9.75 {
		t.Fatalf("group summary = %+v, want 1 session / 9.75", result.Groups[0])
	}
	// The grand total is not group-filtered: it still reflects BOTH releases,
	// proving group_id scopes only the group query, not the total.
	if result.Total == nil || result.Total.SessionCount != 2 || result.Total.TotalAmount != 11.0 {
		t.Fatalf("total = %+v, want two sessions / 11.0 (unfiltered)", result.Total)
	}
}

func TestDaemonCost_InvalidGroupBy(t *testing.T) {
	t.Parallel()
	h := newCostTestHarness(t)
	resp := h.Call(hostproto.MethodCostsSummary, hostproto.CostsSummaryParams{GroupBy: "bad"})
	if resp.Error == nil {
		t.Fatal("expected protocol error")
	}
	if resp.Error.Code != daemonproto.CodeInvalidParams {
		t.Fatalf("error code = %q, want %q", resp.Error.Code, daemonproto.CodeInvalidParams)
	}
}

func (h *costTestHarness) seedCostTask(t *testing.T, projectName, releaseName string) string {
	t.Helper()
	project, err := h.projSvc.Create(context.Background(), model.CreateProject{Name: projectName})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	release, err := h.relSvc.Create(context.Background(), model.CreateRelease{
		ProjectID: project.ID,
		Name:      releaseName,
		Status:    "in_progress",
	})
	if err != nil {
		t.Fatalf("CreateRelease: %v", err)
	}
	task, err := h.taskSvc.Create(context.Background(), model.CreateTask{
		ProjectID: project.ID,
		ReleaseID: release.ID,
		Title:     "Cost task",
	}, activeReleaseFixtureApproval("in_progress"))
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	return task.ID
}

func insertPluginCostRecord(t *testing.T, h *costTestHarness, id, taskID, executorName string, input, output int64, amount float64, completedAt time.Time) {
	t.Helper()
	startedAt := completedAt.Add(-time.Minute)
	sqlitetest.Exec(t, h.store, context.Background(), `
		INSERT INTO cost_records (id, task_id, executor_name, model, input_tokens, output_tokens, duration_ms, cost_usd, started_at, completed_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id,
		taskID,
		executorName,
		"test-model",
		input,
		output,
		int64(time.Minute/time.Millisecond),
		amount,
		startedAt.Format(time.RFC3339),
		completedAt.Format(time.RFC3339),
	)
}
