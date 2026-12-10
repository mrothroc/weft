package weftlocal

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/taskupdate"
)

// TestHandleTaskUpdateInvalidResolveReturnsErrInvalid verifies the in-process
// error contract of the tasks.update handler: a taskupdate.Resolve rejection is
// surfaced as model.ErrInvalid (verifiable via errors.Is) while still preserving
// the underlying neutral resolver sentinel.
//
// The resolver (plugins/weft-local/internal/taskupdate) is deliberately
// model-neutral, so its sentinels (ErrInvalidPriority,
// ErrStatusNeedsDesignConflict) are NOT model.ErrInvalid. The handler is
// responsible for restoring the typed-error contract at the boundary so callers
// can branch on errors.Is(err, model.ErrInvalid) like every other validation
// path in this package.
//
// Regression guard for the v10.0 P2-surfaced bug where the resolver error was
// wrapped only as "invalid update: %w", leaving errors.Is(err, model.ErrInvalid)
// false — invalid-update callers got an opaque error and mapError mis-classified
// it as INTERNAL instead of INVALID_PARAMS.
func TestHandleTaskUpdateInvalidResolveReturnsErrInvalid(t *testing.T) {
	p := testPlugin(t)

	// An empty priority is rejected by taskupdate.Resolve with
	// ErrInvalidPriority. We do not need a real task to exist: Resolve runs
	// before any storage access, so the resolver rejection is reached first.
	empty := ""
	_, err := p.handleTaskUpdate(context.Background(), updateTaskParams{
		ID:       "any-task-id",
		Priority: &empty,
	})
	if err == nil {
		t.Fatal("expected error for empty priority update, got nil")
	}
	if !errors.Is(err, model.ErrInvalid) {
		t.Fatalf("expected errors.Is(err, model.ErrInvalid) == true, got err = %v", err)
	}
	// The underlying neutral resolver sentinel must still be reachable so
	// callers that care about the specific cause are not blinded by the wrap.
	if !errors.Is(err, taskupdate.ErrInvalidPriority) {
		t.Fatalf("expected errors.Is(err, taskupdate.ErrInvalidPriority) == true, got err = %v", err)
	}
}

func TestHandleTaskUpdateNeedsDesignClearRequiresAuditedFields(t *testing.T) {
	p := testPlugin(t)
	ctx := context.Background()

	project, err := p.services.entity.Projects.Create(ctx, model.CreateProject{Name: "design-clear-project"})
	if err != nil {
		t.Fatalf("Create project: %v", err)
	}
	task, err := p.services.entity.Tasks.Create(ctx, model.CreateTask{
		ProjectID:   project.ID,
		Title:       "requires design",
		NeedsDesign: true,
	})
	if err != nil {
		t.Fatalf("Create task: %v", err)
	}

	needsDesign := false
	_, err = p.handleTaskUpdate(ctx, updateTaskParams{
		ID:          task.ID,
		NeedsDesign: &needsDesign,
	})
	if !errors.Is(err, model.ErrInvalid) {
		t.Fatalf("needs_design=false without clear fields error = %v, want ErrInvalid", err)
	}
	if !strings.Contains(err.Error(), "design_cleared_by") {
		t.Fatalf("needs_design=false without clear fields error = %v, want design_cleared_by guidance", err)
	}

	task, err = p.services.entity.Tasks.Create(ctx, model.CreateTask{
		ProjectID:   project.ID,
		Title:       "does not require design",
		NeedsDesign: true,
	})
	if err != nil {
		t.Fatalf("Create second task: %v", err)
	}
	got, err := p.handleTaskUpdate(ctx, updateTaskParams{
		ID:                  task.ID,
		NeedsDesign:         &needsDesign,
		DesignClearedBy:     "alice",
		DesignClearedReason: "no design needed",
	})
	if err != nil {
		t.Fatalf("needs_design=false with clear fields: %v", err)
	}
	updated, ok := got.value.(*model.Task)
	if !ok {
		t.Fatalf("handleTaskUpdate value = %T, want *model.Task", got.value)
	}
	if updated.Status != model.TaskStatusTodo {
		t.Fatalf("updated status = %q, want todo", updated.Status)
	}
}

// TestTasksUpdateInvalidResolveWireContract verifies the wire-boundary contract:
// HandleRequest maps the handler's model.ErrInvalid into a transport
// ProtocolError with Code "INVALID_PARAMS". Before the fix, the resolver error
// was not model.ErrInvalid, so mapError fell through to Code "INTERNAL".
func TestTasksUpdateInvalidResolveWireContract(t *testing.T) {
	p := testPlugin(t)
	ctx := context.Background()

	projResult, err := p.HandleRequest(ctx, "projects", mustMarshal(t, map[string]any{
		"action": "create",
		"name":   "ErrInvalid Project",
	}))
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	var proj struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(projResult, &proj); err != nil {
		t.Fatalf("unmarshal project: %v", err)
	}

	taskResult, err := p.HandleRequest(ctx, "tasks", mustMarshal(t, map[string]any{
		"action":     "create",
		"project_id": proj.ID,
		"name":       "ErrInvalid Task",
		"priority":   "high",
	}))
	if err != nil {
		t.Fatalf("create task: %v", err)
	}
	var task struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(taskResult, &task); err != nil {
		t.Fatalf("unmarshal task: %v", err)
	}

	_, err = p.HandleRequest(ctx, "tasks", mustMarshal(t, map[string]any{
		"action":   "update",
		"id":       task.ID,
		"priority": "",
	}))
	if err == nil {
		t.Fatal("expected error for empty priority update, got nil")
	}
	var pe *ProtocolError
	if !errors.As(err, &pe) {
		t.Fatalf("expected *ProtocolError, got %T: %v", err, err)
	}
	if pe.Code != "INVALID_PARAMS" {
		t.Fatalf("expected ProtocolError Code INVALID_PARAMS, got %q (message: %s)", pe.Code, pe.Message)
	}
}
