package weftlocal

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/taskaudit"
)

// TestTasksUpdateWireDesignClearAndTransitionActor proves the four fields the
// schema previously omitted reach the handler over the real wire boundary
// (HandleRequest -> typed updateTaskParams).
//
// It separates two distinct audit paths, which is why the values are distinct:
//
//   - An audited needs_design clear (design_cleared_by/reason) is AUTHORITATIVE:
//     service.recordTransitionAudit records the design-clear ACTOR as the audit
//     changed_by, overriding the transition actor passed via agent_id.
//   - An ordinary transition with no design clear records agent_id as changed_by
//     and reason as the audit reason.
//
// The backward-compatibility row pins today's behaviour when the caller omits
// all four fields: the same needs_design -> todo update is REFUSED for want of
// the clear pair (the pre-existing contract, unchanged by publishing the fields).
func TestTasksUpdateWireDesignClearAndTransitionActor(t *testing.T) {
	ctx := context.Background()

	seedNeedsDesignTask := func(t *testing.T, p *Plugin) string {
		t.Helper()
		proj, err := p.store.CreateProject(ctx, model.CreateProject{Name: "wire-clear"})
		if err != nil {
			t.Fatalf("CreateProject: %v", err)
		}
		task, err := p.store.CreateTask(ctx, model.CreateTask{
			ProjectID: proj.ID, Title: "needs design audit",
			Status: string(model.TaskStatusNeedsDesign),
		})
		if err != nil {
			t.Fatalf("CreateTask: %v", err)
		}
		if task.Status != model.TaskStatusNeedsDesign {
			t.Fatalf("seeded status = %q, want needs_design", task.Status)
		}
		return task.ID
	}

	seedTodoTask := func(t *testing.T, p *Plugin) string {
		t.Helper()
		proj, err := p.store.CreateProject(ctx, model.CreateProject{Name: "wire-actor"})
		if err != nil {
			t.Fatalf("CreateProject: %v", err)
		}
		task, err := p.store.CreateTask(ctx, model.CreateTask{
			ProjectID: proj.ID, Title: "ordinary transition",
		})
		if err != nil {
			t.Fatalf("CreateTask: %v", err)
		}
		if task.Status != model.TaskStatusTodo {
			t.Fatalf("seeded status = %q, want todo", task.Status)
		}
		return task.ID
	}

	lastTransition := func(t *testing.T, p *Plugin, taskID string) model.StatusTransition {
		t.Helper()
		rows, err := p.store.ListStatusTransitions(ctx, storage.StatusLogFilter{TaskID: taskID})
		if err != nil {
			t.Fatalf("ListStatusTransitions: %v", err)
		}
		if len(rows) == 0 {
			t.Fatalf("no status transitions recorded for %s", taskID)
		}
		return rows[len(rows)-1]
	}

	// The audited clear path: distinct values let us prove WHICH one the audit
	// records. service.recordTransitionAudit treats an audited needs_design
	// clear as authoritative, so changed_by is the design-clear actor
	// ("operator-1"), NOT the transition actor agent_id ("agent-7").
	t.Run("audited clear records the design-clear actor", func(t *testing.T) {
		p := testPlugin(t)
		taskID := seedNeedsDesignTask(t, p)

		raw, err := p.HandleRequest(ctx, "tasks", mustMarshal(t, map[string]any{
			"action":                "update",
			"task_id":               taskID,
			"status":                "todo",
			"agent_id":              "agent-7",
			"design_cleared_by":     "operator-1",
			"design_cleared_reason": "spike only, no design needed",
		}))
		if err != nil {
			t.Fatalf("audited clear refused at the wire: %v", err)
		}
		var decoded struct {
			Status string `json:"status"`
		}
		if err := json.Unmarshal(raw, &decoded); err != nil {
			t.Fatalf("decode update response: %v\nraw: %s", err, raw)
		}
		if decoded.Status != string(model.TaskStatusTodo) {
			t.Fatalf("response status = %q, want todo; raw: %s", decoded.Status, raw)
		}

		after, err := p.store.GetTask(ctx, taskID)
		if err != nil {
			t.Fatalf("GetTask: %v", err)
		}
		if after.Status != model.TaskStatusTodo {
			t.Fatalf("persisted status = %q, want todo", after.Status)
		}

		row := lastTransition(t, p, taskID)
		if row.FromStatus != string(model.TaskStatusNeedsDesign) || row.ToStatus != string(model.TaskStatusTodo) {
			t.Fatalf("transition = %s -> %s, want needs_design -> todo", row.FromStatus, row.ToStatus)
		}
		if row.ChangedBy != "operator-1" {
			t.Errorf("audit changed_by = %q, want operator-1 (the design-clear actor; the clear overrides agent_id)", row.ChangedBy)
		}
		if !strings.HasPrefix(row.Reason, taskaudit.DesignClearReasonPrefix) {
			t.Errorf("audit reason = %q, want prefix %q", row.Reason, taskaudit.DesignClearReasonPrefix)
		}
		if !strings.Contains(row.Reason, "spike only, no design needed") {
			t.Errorf("audit reason = %q, want it to contain the clear reason", row.Reason)
		}
	})

	// The ordinary path: no design clear, so the transition actor agent_id is
	// recorded as changed_by, and the supplied reason is recorded verbatim.
	// todo -> blocked is a legal transition that needs no claimant.
	t.Run("ordinary transition records agent_id and reason", func(t *testing.T) {
		p := testPlugin(t)
		taskID := seedTodoTask(t, p)

		_, err := p.HandleRequest(ctx, "tasks", mustMarshal(t, map[string]any{
			"action":   "update",
			"task_id":  taskID,
			"status":   "blocked",
			"agent_id": "agent-7",
			"reason":   "waiting on upstream dependency",
		}))
		if err != nil {
			t.Fatalf("ordinary transition refused at the wire: %v", err)
		}
		after, err := p.store.GetTask(ctx, taskID)
		if err != nil {
			t.Fatalf("GetTask: %v", err)
		}
		if after.Status != model.TaskStatusBlocked {
			t.Fatalf("persisted status = %q, want blocked", after.Status)
		}

		row := lastTransition(t, p, taskID)
		if row.ChangedBy != "agent-7" {
			t.Errorf("audit changed_by = %q, want agent-7 (the agent_id)", row.ChangedBy)
		}
		if !strings.Contains(row.Reason, "waiting on upstream dependency") {
			t.Errorf("audit reason = %q, want it to contain the supplied reason", row.Reason)
		}
	})

	t.Run("backward compat: omitting the four fields behaves as before", func(t *testing.T) {
		p := testPlugin(t)
		taskID := seedNeedsDesignTask(t, p)

		// Pre-existing contract: a generic update leaving needs_design with no
		// audited clear is refused, naming design_cleared_by as the remedy.
		_, err := p.HandleRequest(ctx, "tasks", mustMarshal(t, map[string]any{
			"action":  "update",
			"task_id": taskID,
			"status":  "todo",
		}))
		if err == nil {
			t.Fatal("update leaving needs_design without the audited clear was admitted; want refusal")
		}
		if !strings.Contains(err.Error(), "design_cleared_by") {
			t.Fatalf("refusal does not name design_cleared_by: %v", err)
		}
		after, err := p.store.GetTask(ctx, taskID)
		if err != nil {
			t.Fatalf("GetTask: %v", err)
		}
		if after.Status != model.TaskStatusNeedsDesign {
			t.Fatalf("refused update mutated status to %q; want needs_design", after.Status)
		}
	})
}
