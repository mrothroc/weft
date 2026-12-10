package service

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/plugins/weft-local/internal/designtransition"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/workflows"
)

// validDesignContent is a test helper containing all required design sections.
const validDesignContent = `<problem_analysis>Test problem</problem_analysis>
<proposed_solution>Test solution</proposed_solution>
<implementation_plan>Test plan</implementation_plan>
<technical_decisions>Test decisions</technical_decisions>
<testing_strategy>Test testing</testing_strategy>
<risk_assessment>Test risks</risk_assessment>`

// newTestDesignService creates a DesignService backed by a real SQLite store.
// It also returns the store so tests can create prerequisite entities.
func newTestDesignService(t *testing.T) (*DesignService, *sqlite.SQLiteStore) {
	t.Helper()
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")
	store, err := sqlite.New(dbPath, tmpDir, false)
	if err != nil {
		t.Fatalf("creating test store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	return NewDesignService(store), store
}

// createTaskForDesigns creates a project and task, returning the task ID.
func createTaskForDesigns(t *testing.T, store *sqlite.SQLiteStore) string {
	t.Helper()
	ctx := context.Background()

	p, err := store.CreateProject(ctx, model.CreateProject{
		Name: "Design Test Project",
	})
	if err != nil {
		t.Fatalf("creating test project: %v", err)
	}

	task, err := store.CreateTask(ctx, model.CreateTask{
		ProjectID: p.ID,
		Title:     "Design Test Task",
	})
	if err != nil {
		t.Fatalf("creating test task: %v", err)
	}

	return task.ID
}

func TestDesignService_Create(t *testing.T) {
	svc, store := newTestDesignService(t)
	taskID := createTaskForDesigns(t, store)

	design, err := svc.Create(context.Background(), model.CreateDesign{
		TaskID:  taskID,
		Content: validDesignContent,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if design.ID == "" {
		t.Error("expected non-empty ID")
	}
	if design.TaskID != taskID {
		t.Errorf("TaskID = %q, want %q", design.TaskID, taskID)
	}
	if design.Content != validDesignContent {
		t.Errorf("Content mismatch")
	}
	if design.Status != "draft" {
		t.Errorf("Status = %q, want %q", design.Status, "draft")
	}
}

func TestDesignService_Create_MissingTaskID(t *testing.T) {
	svc, _ := newTestDesignService(t)

	_, err := svc.Create(context.Background(), model.CreateDesign{
		Content: validDesignContent,
	})
	if err == nil {
		t.Fatal("expected error for missing task_id")
	}
	if !errors.Is(err, model.ErrInvalid) {
		t.Errorf("expected ErrInvalid, got: %v", err)
	}
}

func TestDesignService_Create_MissingContent(t *testing.T) {
	svc, store := newTestDesignService(t)
	taskID := createTaskForDesigns(t, store)

	_, err := svc.Create(context.Background(), model.CreateDesign{
		TaskID: taskID,
	})
	if err == nil {
		t.Fatal("expected error for missing content")
	}
	if !errors.Is(err, model.ErrInvalid) {
		t.Errorf("expected ErrInvalid, got: %v", err)
	}
}

func TestDesignService_Create_MissingSections_NowAllowed(t *testing.T) {
	svc, store := newTestDesignService(t)
	taskID := createTaskForDesigns(t, store)

	// Content with only one section — missing the other five.
	design, err := svc.Create(context.Background(), model.CreateDesign{
		TaskID:  taskID,
		Content: "<problem_analysis>Just this</problem_analysis>",
	})
	if err != nil {
		t.Fatalf("Create should allow missing sections for review gate enforcement: %v", err)
	}
	if design == nil {
		t.Fatal("Create returned nil design")
	}
}

func TestDesignService_Create_DuplicateTaskID(t *testing.T) {
	svc, store := newTestDesignService(t)
	taskID := createTaskForDesigns(t, store)

	_, err := svc.Create(context.Background(), model.CreateDesign{
		TaskID:  taskID,
		Content: validDesignContent,
	})
	if err != nil {
		t.Fatalf("Create first: %v", err)
	}

	_, err = svc.Create(context.Background(), model.CreateDesign{
		TaskID:  taskID,
		Content: validDesignContent,
	})
	if err == nil {
		t.Fatal("expected error for duplicate task_id")
	}
	if !errors.Is(err, model.ErrConflict) {
		t.Errorf("expected ErrConflict, got: %v", err)
	}
}

func TestDesignService_Get(t *testing.T) {
	svc, store := newTestDesignService(t)
	taskID := createTaskForDesigns(t, store)

	created, err := svc.Create(context.Background(), model.CreateDesign{
		TaskID:  taskID,
		Content: validDesignContent,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	fetched, err := svc.Get(context.Background(), created.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if fetched.ID != created.ID {
		t.Errorf("ID = %q, want %q", fetched.ID, created.ID)
	}
	if fetched.TaskID != taskID {
		t.Errorf("TaskID = %q, want %q", fetched.TaskID, taskID)
	}
	if fetched.Content != validDesignContent {
		t.Errorf("Content mismatch")
	}
	if fetched.Status != "draft" {
		t.Errorf("Status = %q, want %q", fetched.Status, "draft")
	}
}

func TestDesignService_GetByTaskID(t *testing.T) {
	svc, store := newTestDesignService(t)
	taskID := createTaskForDesigns(t, store)

	created, err := svc.Create(context.Background(), model.CreateDesign{
		TaskID:  taskID,
		Content: validDesignContent,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	fetched, err := svc.GetByTaskID(context.Background(), taskID)
	if err != nil {
		t.Fatalf("GetByTaskID: %v", err)
	}
	if fetched.ID != created.ID {
		t.Errorf("ID = %q, want %q", fetched.ID, created.ID)
	}
	if fetched.TaskID != taskID {
		t.Errorf("TaskID = %q, want %q", fetched.TaskID, taskID)
	}
}

func TestDesignService_List(t *testing.T) {
	svc, store := newTestDesignService(t)
	ctx := context.Background()

	taskID1 := createTaskForDesigns(t, store)
	taskID2 := createTaskForDesigns(t, store)

	_, err := svc.Create(ctx, model.CreateDesign{
		TaskID:  taskID1,
		Content: validDesignContent,
	})
	if err != nil {
		t.Fatalf("Create 1: %v", err)
	}

	_, err = svc.Create(ctx, model.CreateDesign{
		TaskID:  taskID2,
		Content: validDesignContent,
	})
	if err != nil {
		t.Fatalf("Create 2: %v", err)
	}

	designs, err := svc.List(ctx, storage.DesignFilter{})
	if err != nil {
		t.Fatalf("List all: %v", err)
	}
	if len(designs) != 2 {
		t.Errorf("expected 2 designs, got %d", len(designs))
	}

	designs, err = svc.List(ctx, storage.DesignFilter{TaskID: taskID1})
	if err != nil {
		t.Fatalf("List by task_id: %v", err)
	}
	if len(designs) != 1 {
		t.Errorf("expected 1 design for task, got %d", len(designs))
	}
	if designs[0].TaskID != taskID1 {
		t.Errorf("TaskID = %q, want %q", designs[0].TaskID, taskID1)
	}
}

func TestDesignService_Update_Content(t *testing.T) {
	svc, store := newTestDesignService(t)
	taskID := createTaskForDesigns(t, store)

	created, err := svc.Create(context.Background(), model.CreateDesign{
		TaskID:  taskID,
		Content: validDesignContent,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	newContent := strings.Replace(validDesignContent, "Test problem", "Updated problem", 1)
	updated, err := svc.Update(context.Background(), created.ID, model.UpdateDesign{
		Content: &newContent,
	})
	if err != nil {
		t.Fatalf("Update content: %v", err)
	}
	if updated.Content != newContent {
		t.Errorf("Content not updated")
	}
	if updated.Status != "draft" {
		t.Errorf("Status = %q, want %q", updated.Status, "draft")
	}
}

// TestDesignService_AttestedDesignPassesReviewCleanGate pins that an
// attestation-approved design projects transition evidence the review-clean
// gate accepts. Approval itself happens in Attest; DesignService.Update's
// approval refusal is covered by the BlocksApprovalWithoutReviewEvidence test.
func TestDesignService_AttestedDesignPassesReviewCleanGate(t *testing.T) {
	attest, store, task, design, command := attestationFixture(t, model.TaskStatusDesignReady)
	out, err := attest.Attest(context.Background(), command)
	if err != nil {
		t.Fatal(err)
	}
	if out.Design.Status != "approved" || out.Task.Status != model.TaskStatusReadyForImplementation {
		t.Fatalf("atomic approval: %+v", out)
	}
	svc := NewDesignService(store, WithReviewResultStore(store))
	evidence, err := designtransition.Evidence(context.Background(), svc.approvalPorts(), out.Design)
	if err != nil {
		t.Fatal(err)
	}
	result, err := designtransition.ReviewCleanGate(context.Background(), evidence)
	if err != nil || !result.Passed {
		t.Fatalf("attestation projection rejected: %+v / %v", result, err)
	}
	if design.TaskID != task.ID {
		t.Fatal("wrong fixture artifact")
	}
}

func TestDesignService_Update_Status_DraftToRejected(t *testing.T) {
	svc, store := newTestDesignService(t)
	taskID := createTaskForDesigns(t, store)

	created, err := svc.Create(context.Background(), model.CreateDesign{
		TaskID:  taskID,
		Content: validDesignContent,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	rejected := "rejected"
	updated, err := svc.Update(context.Background(), created.ID, model.UpdateDesign{
		Status: &rejected,
	})
	if err != nil {
		t.Fatalf("Update to rejected: %v", err)
	}
	if updated.Status != "rejected" {
		t.Errorf("Status = %q, want %q", updated.Status, "rejected")
	}
}

func TestDesignService_Update_Status_BlocksApprovalWithoutReviewEvidence(t *testing.T) {
	svc, store := newTestDesignService(t)
	taskID := createTaskForDesigns(t, store)

	created, err := svc.Create(context.Background(), model.CreateDesign{
		TaskID:  taskID,
		Content: validDesignContent,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	approved := "approved"
	_, err = svc.Update(context.Background(), created.ID, model.UpdateDesign{Status: &approved})
	if err == nil {
		t.Fatal("expected unaudited approval refusal")
	}
	if !errors.Is(err, model.ErrInvalid) {
		t.Fatalf("expected ErrInvalid, got: %v", err)
	}
	if !strings.Contains(err.Error(), "--override-reason") {
		t.Fatalf("expected override guidance, got: %v", err)
	}
}

func TestDesignService_Update_InvalidStatus(t *testing.T) {
	svc, store := newTestDesignService(t)
	taskID := createTaskForDesigns(t, store)

	created, err := svc.Create(context.Background(), model.CreateDesign{
		TaskID:  taskID,
		Content: validDesignContent,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	bogus := "pending"
	_, err = svc.Update(context.Background(), created.ID, model.UpdateDesign{
		Status: &bogus,
	})
	if err == nil {
		t.Fatal("expected error for invalid status")
	}
	if !errors.Is(err, model.ErrInvalid) {
		t.Errorf("expected ErrInvalid, got: %v", err)
	}
}

func TestDesignService_Update_MissingSections(t *testing.T) {
	svc, store := newTestDesignService(t)
	taskID := createTaskForDesigns(t, store)

	created, err := svc.Create(context.Background(), model.CreateDesign{
		TaskID:  taskID,
		Content: validDesignContent,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	badContent := "<problem_analysis>Only one section</problem_analysis>"
	_, err = svc.Update(context.Background(), created.ID, model.UpdateDesign{
		Content: &badContent,
	})
	if err == nil {
		t.Fatal("expected error for missing sections in content update")
	}
	if !errors.Is(err, model.ErrInvalid) {
		t.Errorf("expected ErrInvalid, got: %v", err)
	}
}

func TestDesignService_Delete(t *testing.T) {
	svc, store := newTestDesignService(t)
	taskID := createTaskForDesigns(t, store)

	created, err := svc.Create(context.Background(), model.CreateDesign{
		TaskID:  taskID,
		Content: validDesignContent,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	if err := svc.Delete(context.Background(), created.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}

	_, err = svc.Get(context.Background(), created.ID)
	if err == nil {
		t.Fatal("expected error after delete")
	}
	if !errors.Is(err, model.ErrNotFound) {
		t.Errorf("expected ErrNotFound, got: %v", err)
	}
}

// --- Auto-transition tests ---

// newTestDesignServiceWithAutoTransition creates a DesignService with task auto-transition enabled.
// It returns the service and the underlying store for creating test entities.
func newTestDesignServiceWithAutoTransition(t *testing.T) (*DesignService, *sqlite.SQLiteStore) {
	t.Helper()
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")
	store, err := sqlite.New(dbPath, tmpDir, false)
	if err != nil {
		t.Fatalf("creating test store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	return NewDesignService(store, WithTaskStore(store), WithStatusLogStore(store)), store
}

// createTaskWithStatus creates a project and task with the specified status, returning the task ID.
func createTaskWithStatus(t *testing.T, store *sqlite.SQLiteStore, status model.TaskStatus) string {
	t.Helper()
	ctx := context.Background()

	p, err := store.CreateProject(ctx, model.CreateProject{
		Name: "Auto-Transition Test Project",
	})
	if err != nil {
		t.Fatalf("creating test project: %v", err)
	}

	task, err := store.CreateTask(ctx, model.CreateTask{
		ProjectID: p.ID,
		Title:     "Auto-Transition Test Task",
	})
	if err != nil {
		t.Fatalf("creating test task: %v", err)
	}

	// Transition to the desired status step by step.
	if status != model.TaskStatusTodo {
		targetStatus := status
		_, err = store.UpdateTaskLifecycle(ctx, task.ID, testDesignTaskLifecycleUpdate{
			status:            &targetStatus,
			expectedUpdatedAt: &task.UpdatedAt,
		})
		if err != nil {
			t.Fatalf("setting task status to %q: %v", status, err)
		}
	}

	return task.ID
}

type testDesignTaskLifecycleUpdate struct {
	status            *model.TaskStatus
	expectedUpdatedAt *time.Time
}

func (u testDesignTaskLifecycleUpdate) Status() *model.TaskStatus     { return u.status }
func (u testDesignTaskLifecycleUpdate) ClaimedBy() *string            { return nil }
func (u testDesignTaskLifecycleUpdate) ClaimedAt() **time.Time        { return nil }
func (u testDesignTaskLifecycleUpdate) CompletedAt() **time.Time      { return nil }
func (u testDesignTaskLifecycleUpdate) AssignedTo() *string           { return nil }
func (u testDesignTaskLifecycleUpdate) ExpectedUpdatedAt() *time.Time { return u.expectedUpdatedAt }

func TestDesignAutoTransition_Store(t *testing.T) {
	svc, store := newTestDesignServiceWithAutoTransition(t)
	ctx := context.Background()

	// Create a task in "needs_design" status.
	taskID := createTaskWithStatus(t, store, model.TaskStatusNeedsDesign)

	// Store a design for the task.
	_, err := svc.Create(ctx, model.CreateDesign{
		TaskID:  taskID,
		Content: validDesignContent,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	// Verify the task auto-transitioned to "design_ready".
	task, err := store.GetTask(ctx, taskID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if task.Status != "design_ready" {
		t.Errorf("task status = %q, want %q", task.Status, "design_ready")
	}

	// Verify audit log entry was created.
	logs, err := store.ListStatusTransitions(ctx, storage.StatusLogFilter{TaskID: taskID})
	if err != nil {
		t.Fatalf("ListStatusTransitions: %v", err)
	}
	if len(logs) == 0 {
		t.Fatal("expected at least one audit log entry")
	}
	last := logs[0] // most recent
	if last.FromStatus != "needs_design" {
		t.Errorf("log.FromStatus = %q, want %q", last.FromStatus, "needs_design")
	}
	if last.ToStatus != "design_ready" {
		t.Errorf("log.ToStatus = %q, want %q", last.ToStatus, "design_ready")
	}
	if last.ChangedBy != "system" {
		t.Errorf("log.ChangedBy = %q, want %q", last.ChangedBy, "system")
	}
}

// TestDesignAutoTransition_Store_FromClaimed_PreservesAuthorClaim is the
// CLAIM CONTINUITY regression test (ADR 0001, decision 1).
//
// This test previously asserted the OPPOSITE — that storing a design CLEARS
// the author's claim — and it was inverted deliberately rather than deleted,
// because the behaviour it pinned is the defect ADR 0001 exists to remove.
// Clearing the claim here left the task sitting at design_ready and then
// ready_for_implementation owned by nobody, which is precisely the seam
// through which an orchestrator spawns a different agent to implement a design
// it never wrote.
//
// Design and implementation are ONE work session, so the author keeps the task
// across the design path. A genuine handoff remains possible, but it must be an
// explicit audited waiver rather than a silent re-claim.
func TestDesignAutoTransition_Store_FromClaimed_PreservesAuthorClaim(t *testing.T) {
	svc, store := newTestDesignServiceWithAutoTransition(t)
	ctx := context.Background()
	taskID := createTaskWithStatus(t, store, model.TaskStatusTodo)

	taskSvc := NewTaskService(DepsFromFullStore(store))
	if _, err := taskSvc.Claim(ctx, taskID, "designer-agent"); err != nil {
		t.Fatalf("Claim: %v", err)
	}

	_, err := svc.Create(ctx, model.CreateDesign{
		TaskID:  taskID,
		Content: validDesignContent,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	task, err := store.GetTask(ctx, taskID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if task.Status != model.TaskStatusDesignReady {
		t.Errorf("task status = %q, want %q", task.Status, model.TaskStatusDesignReady)
	}
	if task.ClaimedBy != "designer-agent" {
		t.Errorf("ClaimedBy = %q, want %q retained across the design path; the author's claim must survive so implementation cannot be silently handed to another agent",
			task.ClaimedBy, "designer-agent")
	}
	if task.ClaimedAt == nil {
		t.Error("ClaimedAt = nil, want the original claim timestamp retained alongside ClaimedBy")
	}
}

func TestDesignAutoTransition_Store_FromClaimed_StockProcessResolver(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	ctx := context.Background()
	_, store := newTestDesignServiceWithAutoTransition(t)

	resolver, err := process.NewProcessResolver(ctx, t.TempDir(), process.NewProcessProviderFromMap(map[string][]byte{
		"software-engineering": workflows.MustRead("software-engineering"),
	}))
	if err != nil {
		t.Fatalf("create stock process resolver: %v", err)
	}
	project, err := store.CreateProject(ctx, model.CreateProject{Name: "Stock Design Project", ProcessName: "software-engineering"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	tasks := NewTaskService(DepsFromFullStore(store), WithProcessResolver(resolver))
	task, err := tasks.Create(ctx, model.CreateTask{ProjectID: project.ID, Title: "Stock design task", NeedsDesign: true}, WithoutDefaultBacklogResolution())
	if err != nil {
		t.Fatalf("Create task: %v", err)
	}
	if task.Status != model.TaskStatusNeedsDesign {
		t.Fatalf("task status = %q, want %q", task.Status, model.TaskStatusNeedsDesign)
	}
	claimed, err := tasks.Claim(ctx, task.ID, "designer-agent")
	if err != nil {
		t.Fatalf("Claim: %v", err)
	}
	if claimed.Status != model.TaskStatusClaimed {
		t.Fatalf("claimed status = %q, want %q", claimed.Status, model.TaskStatusClaimed)
	}

	svc := NewDesignService(store, WithTaskLifecyclePort(tasks))
	if _, err := svc.Create(ctx, model.CreateDesign{TaskID: task.ID, Content: validDesignContent}); err != nil {
		t.Fatalf("Create design: %v", err)
	}
	task, err = store.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if task.Status != model.TaskStatusDesignReady {
		t.Fatalf("task status = %q, want %q through the stock claimed -> needs_design -> design_ready path", task.Status, model.TaskStatusDesignReady)
	}
	if task.ClaimedBy != "designer-agent" {
		t.Fatalf("ClaimedBy = %q, want the author's claim retained", task.ClaimedBy)
	}
}

// skippedDesignHopPort models a process where the claimed -> needs_design hop is
// silently skipped: TransitionTask reports success but leaves the row claimed.
// The call ceiling turns a missing termination guard into a failed assertion
// instead of a stack overflow.
type skippedDesignHopPort struct {
	task           *model.Task
	getCalls       int
	designHopCalls int
}

func (p *skippedDesignHopPort) GetTask(context.Context, string) (*model.Task, error) {
	p.getCalls++
	if p.getCalls > 2 {
		return nil, errors.New("termination guard re-entered claimed -> design_ready")
	}
	task := *p.task
	return &task, nil
}

func (p *skippedDesignHopPort) TransitionTask(_ context.Context, _ string, command TaskTransitionCommand) (*model.Task, error) {
	if command.Status == model.TaskStatusNeedsDesign {
		p.designHopCalls++
	}
	task := *p.task
	return &task, nil
}

func (p *skippedDesignHopPort) TransitionTaskAndClearClaim(context.Context, string, TaskClearClaimCommand) (*model.Task, error) {
	task := *p.task
	return &task, nil
}

func TestDesignAutoTransition_ClaimedDesignReadyStopsWhenDesignHopSkipped(t *testing.T) {
	port := &skippedDesignHopPort{task: &model.Task{ID: "task-guard", Status: model.TaskStatusClaimed}}
	svc := NewDesignService(nil, WithTaskLifecyclePort(port))
	if err := svc.autoTransitionTask(context.Background(), "task-guard", model.TaskStatusDesignReady, "guard"); err != nil {
		t.Fatalf("autoTransitionTask: %v", err)
	}
	if port.designHopCalls != 1 || port.getCalls != 2 {
		t.Fatalf("design hop attempts = %d, task reads = %d; want one hop and two reads (the guard must abort the unchanged claimed row)", port.designHopCalls, port.getCalls)
	}
}

func TestDesignAutoTransition_Store_FromTodo(t *testing.T) {
	svc, store := newTestDesignServiceWithAutoTransition(t)
	ctx := context.Background()

	// Task starts in "todo" — needs to transition to needs_design first (valid),
	// but actually todo→needs_design→design_ready is two steps. The auto-transition
	// should handle todo→needs_design if the state machine allows it.
	// But the state machine does NOT allow todo→design_ready directly.
	// So storing a design on a "todo" task should silently skip (no valid transition).
	taskID := createTaskWithStatus(t, store, model.TaskStatusTodo)

	_, err := svc.Create(ctx, model.CreateDesign{
		TaskID:  taskID,
		Content: validDesignContent,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	// Task should remain "todo" — no valid transition from todo to design_ready.
	task, err := store.GetTask(ctx, taskID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if task.Status != "todo" {
		t.Errorf("task status = %q, want %q (should remain unchanged)", task.Status, "todo")
	}
}

func TestDesignAutoTransition_Store_NoTaskStore(t *testing.T) {
	// When the DesignService has no task store, design creation should still work
	// (auto-transition is silently skipped).
	svc, store := newTestDesignService(t)
	taskID := createTaskForDesigns(t, store)

	_, err := svc.Create(context.Background(), model.CreateDesign{
		TaskID:  taskID,
		Content: validDesignContent,
	})
	if err != nil {
		t.Fatalf("Create should succeed without task store: %v", err)
	}
}

// recordingDesignStore counts the design writes the service performs inside its
// transaction. It wraps the real SQLite store so a test can prove the design
// row and its task transition committed or rolled back together, rather than a
// create being compensated after the fact with a delete.
type recordingDesignStore struct {
	*sqlite.SQLiteStore
	creates int
	deletes int
}

func (s *recordingDesignStore) WithTx(ctx context.Context, fn func(storage.Store) error) error {
	return s.SQLiteStore.WithTx(ctx, func(tx storage.Store) error {
		return fn(&recordingDesignTxStore{Store: tx, rec: s})
	})
}

type recordingDesignTxStore struct {
	storage.Store
	rec *recordingDesignStore
}

func (t *recordingDesignTxStore) CreateDesign(ctx context.Context, p model.CreateDesign) (*model.Design, error) {
	t.rec.creates++
	return t.Store.CreateDesign(ctx, p)
}

func (t *recordingDesignTxStore) DeleteDesign(ctx context.Context, id string) error {
	t.rec.deletes++
	return t.Store.DeleteDesign(ctx, id)
}

func newRecordingDesignStore(t *testing.T) (*recordingDesignStore, *sqlite.SQLiteStore) {
	t.Helper()
	tmpDir := t.TempDir()
	store, err := sqlite.New(filepath.Join(tmpDir, "test.db"), tmpDir, false)
	if err != nil {
		t.Fatalf("creating test store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return &recordingDesignStore{SQLiteStore: store}, store
}

// refusingDesignLifecyclePort fails every transition after the task read, so
// the test exercises a refusal that reaches Create from inside the transaction.
type refusingDesignLifecyclePort struct{ err error }

func (p refusingDesignLifecyclePort) GetTask(context.Context, string) (*model.Task, error) {
	return &model.Task{ID: "task", Status: model.TaskStatusNeedsDesign}, nil
}

func (p refusingDesignLifecyclePort) TransitionTask(context.Context, string, TaskTransitionCommand) (*model.Task, error) {
	return nil, p.err
}

func (p refusingDesignLifecyclePort) TransitionTaskAndClearClaim(context.Context, string, TaskClearClaimCommand) (*model.Task, error) {
	return nil, p.err
}

// panickingDesignLifecyclePort models a crash injected after the design write
// but before the transition completes, inside the transaction.
type panickingDesignLifecyclePort struct{}

func (panickingDesignLifecyclePort) GetTask(context.Context, string) (*model.Task, error) {
	return &model.Task{ID: "task", Status: model.TaskStatusNeedsDesign}, nil
}

func (panickingDesignLifecyclePort) TransitionTask(context.Context, string, TaskTransitionCommand) (*model.Task, error) {
	panic("injected crash between design create and transition commit")
}

func (panickingDesignLifecyclePort) TransitionTaskAndClearClaim(context.Context, string, TaskClearClaimCommand) (*model.Task, error) {
	panic("injected crash between design create and transition commit")
}

// TestDesignCreateRollsBackDesignWhenTransitionRefusedInTx proves the design
// row and the design_ready transition commit or roll back together: a refused
// transition leaves no design row behind, and no compensating delete is needed
// because the create itself was rolled back.
func TestDesignCreateRollsBackDesignWhenTransitionRefusedInTx(t *testing.T) {
	rec, store := newRecordingDesignStore(t)
	ctx := context.Background()
	taskID := createTaskWithStatus(t, store, model.TaskStatusNeedsDesign)
	refusal := errors.New("refused transition inside transaction")
	svc := NewDesignService(rec, WithTaskLifecyclePortFactory(func(storage.Store) TaskLifecyclePort {
		return refusingDesignLifecyclePort{err: refusal}
	}))

	design, err := svc.Create(ctx, model.CreateDesign{TaskID: taskID, Content: validDesignContent})
	if !errors.Is(err, refusal) || design != nil {
		t.Fatalf("Create = (%+v, %v), want refusal %v and nil design", design, err, refusal)
	}
	if rec.creates != 1 || rec.deletes != 0 {
		t.Fatalf("store design writes: creates=%d deletes=%d; want one atomic create and no compensating delete", rec.creates, rec.deletes)
	}
	if stored, err := store.GetDesignByTaskID(ctx, taskID); !errors.Is(err, model.ErrNotFound) || stored != nil {
		t.Fatalf("refused transition left a design committed: stored=%+v err=%v", stored, err)
	}
}

// TestDesignCreateCrashWindowClosed injects a crash after the design write but
// before the transition completes, inside the transaction. The design must not
// exist afterwards: it is rolled back, never deleted afterwards. Moving the
// transition outside the WithTx makes this test go red.
func TestDesignCreateCrashWindowClosed(t *testing.T) {
	rec, store := newRecordingDesignStore(t)
	ctx := context.Background()
	taskID := createTaskWithStatus(t, store, model.TaskStatusNeedsDesign)
	svc := NewDesignService(rec, WithTaskLifecyclePortFactory(func(storage.Store) TaskLifecyclePort {
		return panickingDesignLifecyclePort{}
	}))

	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("expected the injected crash to propagate")
			}
		}()
		_, _ = svc.Create(ctx, model.CreateDesign{TaskID: taskID, Content: validDesignContent})
	}()

	if rec.creates != 1 || rec.deletes != 0 {
		t.Fatalf("store design writes: creates=%d deletes=%d; want one atomic create and no compensating delete", rec.creates, rec.deletes)
	}
	if stored, err := store.GetDesignByTaskID(ctx, taskID); !errors.Is(err, model.ErrNotFound) || stored != nil {
		t.Fatalf("crash window left a design committed: stored=%+v err=%v", stored, err)
	}
}

// TestDesignCreateCommitsDesignAndTransitionTogether is the positive control:
// a successful Create commits both the design row and the design_ready
// transition, with no compensating delete.
func TestDesignCreateCommitsDesignAndTransitionTogether(t *testing.T) {
	rec, store := newRecordingDesignStore(t)
	ctx := context.Background()
	taskID := createTaskWithStatus(t, store, model.TaskStatusNeedsDesign)
	tasks := NewTaskService(DepsFromFullStore(rec))
	svc := NewDesignService(rec, WithTaskLifecyclePortFactory(func(tx storage.Store) TaskLifecyclePort {
		return tasks.InTransaction(tx)
	}))

	design, err := svc.Create(ctx, model.CreateDesign{TaskID: taskID, Content: validDesignContent})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if design == nil {
		t.Fatal("Create returned a nil design")
	}
	if rec.creates != 1 || rec.deletes != 0 {
		t.Fatalf("store design writes: creates=%d deletes=%d; want one atomic create and no compensating delete", rec.creates, rec.deletes)
	}
	if stored, err := store.GetDesignByTaskID(ctx, taskID); err != nil || stored == nil {
		t.Fatalf("committed design missing: stored=%+v err=%v", stored, err)
	}
	task, err := store.GetTask(ctx, taskID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if task.Status != model.TaskStatusDesignReady {
		t.Fatalf("task status = %q, want %q", task.Status, model.TaskStatusDesignReady)
	}
}
