package embeddedstorage

import (
	"context"
	"encoding/json"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// setupAppendOnlyTest creates an in-memory SQLite store, registers handlers,
// and creates a project + task for FK-constrained entities.
func setupAppendOnlyTest(t *testing.T) (*EmbeddedTransport, storage.Store, string) {
	t.Helper()
	transport, store, projectID := newTestTransport(t)

	ctx := context.Background()

	// Create a task for FK constraints.
	task, err := store.CreateTask(ctx, model.CreateTask{
		ProjectID: projectID,
		Title:     "test-task",
	})
	if err != nil {
		t.Fatalf("create task: %v", err)
	}

	return transport, store, task.ID
}

// --- Review Results ---

func TestStorageHandler_ReviewResult_CreateGetList(t *testing.T) {
	transport, _, taskID := setupAppendOnlyTest(t)

	// Create a review result.
	createResult := sendStorage(t, transport, "create", map[string]any{
		"entity": "review_results",
		"body": map[string]any{
			"task_id":       taskID,
			"review_type":   "design",
			"verdict":       "approved",
			"findings_json": `[{"severity":"info","message":"looks good"}]`,
		},
	})

	var created model.ReviewResult
	if err := json.Unmarshal(createResult, &created); err != nil {
		t.Fatalf("unmarshal created review result: %v", err)
	}
	if created.ID == "" {
		t.Fatal("created review result has empty ID")
	}
	if created.TaskID != taskID {
		t.Errorf("task_id = %q, want %q", created.TaskID, taskID)
	}
	if created.ReviewType != "design" {
		t.Errorf("review_type = %q, want %q", created.ReviewType, "design")
	}
	if created.Verdict != "approved" {
		t.Errorf("verdict = %q, want %q", created.Verdict, "approved")
	}

	// Get the review result by ID.
	getResult := sendStorage(t, transport, "get", map[string]any{
		"entity": "review_results",
		"id":     created.ID,
	})

	var got model.ReviewResult
	if err := json.Unmarshal(getResult, &got); err != nil {
		t.Fatalf("unmarshal get review result: %v", err)
	}
	if got.ID != created.ID {
		t.Errorf("get ID = %q, want %q", got.ID, created.ID)
	}

	// List review results for the task.
	listResult := sendStorage(t, transport, "list", map[string]any{
		"entity": "review_results",
		"filter": map[string]any{
			"task_id": taskID,
		},
	})

	var listEnvelope struct {
		Data []model.ReviewResult `json:"data"`
	}
	if err := json.Unmarshal(listResult, &listEnvelope); err != nil {
		t.Fatalf("unmarshal list review results: %v", err)
	}
	if len(listEnvelope.Data) != 1 {
		t.Fatalf("list returned %d results, want 1", len(listEnvelope.Data))
	}
	if listEnvelope.Data[0].ID != created.ID {
		t.Errorf("list[0].ID = %q, want %q", listEnvelope.Data[0].ID, created.ID)
	}
}

func TestStorageHandler_ReviewResult_ListForwardsFilter(t *testing.T) {
	transport, store, taskID := setupAppendOnlyTest(t)
	ctx := context.Background()

	project, err := store.CreateProject(ctx, model.CreateProject{Name: "review-result-filter"})
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	otherTask, err := store.CreateTask(ctx, model.CreateTask{ProjectID: project.ID, Title: "other-task"})
	if err != nil {
		t.Fatalf("create other task: %v", err)
	}
	releaseA, err := store.CreateRelease(ctx, model.CreateRelease{ProjectID: project.ID, Name: "release-a"})
	if err != nil {
		t.Fatalf("create release A: %v", err)
	}
	releaseB, err := store.CreateRelease(ctx, model.CreateRelease{ProjectID: project.ID, Name: "release-b"})
	if err != nil {
		t.Fatalf("create release B: %v", err)
	}

	matching, err := store.CreateReviewResult(ctx, model.CreateReviewResult{
		TaskID:       taskID,
		ReleaseID:    releaseA.ID,
		ReviewType:   model.ReviewTypeCode,
		Verdict:      model.ReviewVerdictApproved,
		FindingsJSON: `[]`,
	})
	if err != nil {
		t.Fatalf("create matching review result: %v", err)
	}
	if _, err := store.CreateReviewResult(ctx, model.CreateReviewResult{
		TaskID:       taskID,
		ReleaseID:    releaseA.ID,
		ReviewType:   model.ReviewTypeDesign,
		Verdict:      model.ReviewVerdictApproved,
		FindingsJSON: `[]`,
	}); err != nil {
		t.Fatalf("create wrong type review result: %v", err)
	}
	if _, err := store.CreateReviewResult(ctx, model.CreateReviewResult{
		TaskID:       otherTask.ID,
		ReleaseID:    releaseB.ID,
		ReviewType:   model.ReviewTypeCode,
		Verdict:      model.ReviewVerdictApproved,
		FindingsJSON: `[]`,
	}); err != nil {
		t.Fatalf("create wrong release review result: %v", err)
	}

	listResult := sendStorage(t, transport, "list", map[string]any{
		"entity": "review_results",
		"filter": map[string]any{
			"task_id":     taskID,
			"release_id":  releaseA.ID,
			"review_type": model.ReviewTypeCode,
			"limit":       1,
			"offset":      0,
		},
	})

	var listEnvelope struct {
		Data []model.ReviewResult `json:"data"`
	}
	if err := json.Unmarshal(listResult, &listEnvelope); err != nil {
		t.Fatalf("unmarshal list review results: %v", err)
	}
	if len(listEnvelope.Data) != 1 {
		t.Fatalf("list returned %d results, want 1", len(listEnvelope.Data))
	}
	if listEnvelope.Data[0].ID != matching.ID {
		t.Fatalf("list[0].ID = %q, want matching %q", listEnvelope.Data[0].ID, matching.ID)
	}
}

func TestStorageHandler_ReviewResult_ListEmpty(t *testing.T) {
	transport, _, _ := setupAppendOnlyTest(t)

	listResult := sendStorage(t, transport, "list", map[string]any{
		"entity": "review_results",
		"filter": map[string]any{
			"task_id": "nonexistent-task",
		},
	})

	var listEnvelope struct {
		Data []model.ReviewResult `json:"data"`
	}
	if err := json.Unmarshal(listResult, &listEnvelope); err != nil {
		t.Fatalf("unmarshal list review results: %v", err)
	}
	if len(listEnvelope.Data) != 0 {
		t.Errorf("list returned %d results, want 0", len(listEnvelope.Data))
	}
}

func TestStorageHandler_ReviewResult_GetMissingReturnsNotFound(t *testing.T) {
	transport, _, _ := setupAppendOnlyTest(t)

	pe := sendStorageErr(t, transport, "get", map[string]any{
		"entity": "review_results",
		"id":     "missing-review-result",
	})
	if pe.Code != "NOT_FOUND" {
		t.Fatalf("error code = %q, want NOT_FOUND", pe.Code)
	}
}

// --- Status Transitions ---

func TestStorageHandler_StatusTransition_CreateList(t *testing.T) {
	transport, _, taskID := setupAppendOnlyTest(t)

	// Create a status transition.
	createResult := sendStorage(t, transport, "create", map[string]any{
		"entity": "status_transitions",
		"body": map[string]any{
			"task_id":     taskID,
			"from_status": "todo",
			"to_status":   "in_progress",
			"changed_by":  "test-agent",
			"reason":      "starting work",
		},
	})

	var created model.StatusTransition
	if err := json.Unmarshal(createResult, &created); err != nil {
		t.Fatalf("unmarshal created status transition: %v", err)
	}
	if created.ID == "" {
		t.Fatal("created status transition has empty ID")
	}
	if created.TaskID != taskID {
		t.Errorf("task_id = %q, want %q", created.TaskID, taskID)
	}
	if created.FromStatus != "todo" {
		t.Errorf("from_status = %q, want %q", created.FromStatus, "todo")
	}
	if created.ToStatus != "in_progress" {
		t.Errorf("to_status = %q, want %q", created.ToStatus, "in_progress")
	}

	// List status transitions.
	listResult := sendStorage(t, transport, "list", map[string]any{
		"entity": "status_transitions",
		"filter": map[string]any{
			"task_id": taskID,
		},
	})

	var listEnvelope struct {
		Data []model.StatusTransition `json:"data"`
	}
	if err := json.Unmarshal(listResult, &listEnvelope); err != nil {
		t.Fatalf("unmarshal list status transitions: %v", err)
	}
	if len(listEnvelope.Data) != 1 {
		t.Fatalf("list returned %d results, want 1", len(listEnvelope.Data))
	}
	if listEnvelope.Data[0].ID != created.ID {
		t.Errorf("list[0].ID = %q, want %q", listEnvelope.Data[0].ID, created.ID)
	}
}

// --- Task Progress ---

func TestStorageHandler_TaskProgress_CreateList(t *testing.T) {
	transport, _, taskID := setupAppendOnlyTest(t)

	// Create a task progress entry.
	createResult := sendStorage(t, transport, "create", map[string]any{
		"entity": "task_progress",
		"body": map[string]any{
			"task_id":    taskID,
			"percentage": 50,
			"notes":      "halfway there",
		},
	})

	var created model.TaskProgress
	if err := json.Unmarshal(createResult, &created); err != nil {
		t.Fatalf("unmarshal created task progress: %v", err)
	}
	if created.ID == "" {
		t.Fatal("created task progress has empty ID")
	}
	if created.TaskID != taskID {
		t.Errorf("task_id = %q, want %q", created.TaskID, taskID)
	}
	if created.Percentage != 50 {
		t.Errorf("percentage = %d, want 50", created.Percentage)
	}

	// List task progress entries.
	listResult := sendStorage(t, transport, "list", map[string]any{
		"entity": "task_progress",
		"filter": map[string]any{
			"task_id": taskID,
		},
	})

	var listEnvelope struct {
		Data []model.TaskProgress `json:"data"`
	}
	if err := json.Unmarshal(listResult, &listEnvelope); err != nil {
		t.Fatalf("unmarshal list task progress: %v", err)
	}
	if len(listEnvelope.Data) != 1 {
		t.Fatalf("list returned %d results, want 1", len(listEnvelope.Data))
	}
	if listEnvelope.Data[0].ID != created.ID {
		t.Errorf("list[0].ID = %q, want %q", listEnvelope.Data[0].ID, created.ID)
	}
}

// --- Work Logs ---

func TestStorageHandler_WorkLog_CreateList(t *testing.T) {
	transport, _, taskID := setupAppendOnlyTest(t)

	// Create a work log entry.
	createResult := sendStorage(t, transport, "create", map[string]any{
		"entity": "work_logs",
		"body": map[string]any{
			"task_id":    taskID,
			"agent_name": "test-agent",
			"event_type": "claim",
			"summary":    "claimed the task",
		},
	})

	var created model.WorkLog
	if err := json.Unmarshal(createResult, &created); err != nil {
		t.Fatalf("unmarshal created work log: %v", err)
	}
	if created.ID == "" {
		t.Fatal("created work log has empty ID")
	}
	if created.TaskID != taskID {
		t.Errorf("task_id = %q, want %q", created.TaskID, taskID)
	}
	if created.AgentName != "test-agent" {
		t.Errorf("agent_name = %q, want %q", created.AgentName, "test-agent")
	}

	// List work logs.
	listResult := sendStorage(t, transport, "list", map[string]any{
		"entity": "work_logs",
		"filter": map[string]any{
			"task_id": taskID,
		},
	})

	var listEnvelope struct {
		Data []model.WorkLog `json:"data"`
	}
	if err := json.Unmarshal(listResult, &listEnvelope); err != nil {
		t.Fatalf("unmarshal list work logs: %v", err)
	}
	if len(listEnvelope.Data) != 1 {
		t.Fatalf("list returned %d results, want 1", len(listEnvelope.Data))
	}
	if listEnvelope.Data[0].ID != created.ID {
		t.Errorf("list[0].ID = %q, want %q", listEnvelope.Data[0].ID, created.ID)
	}
}

// --- Agents ---

func TestStorageHandler_Agent_CreateIdempotent(t *testing.T) {
	transport, _, _ := setupAppendOnlyTest(t)

	// Create an agent via GetOrCreateAgent (mapped to "create").
	createResult1 := sendStorage(t, transport, "create", map[string]any{
		"entity": "agents",
		"body": map[string]any{
			"name": "test-agent",
			"type": "autonomous",
		},
	})

	var agent1 model.Agent
	if err := json.Unmarshal(createResult1, &agent1); err != nil {
		t.Fatalf("unmarshal agent1: %v", err)
	}
	if agent1.ID == "" {
		t.Fatal("agent1 has empty ID")
	}
	if agent1.Name != "test-agent" {
		t.Errorf("agent1.Name = %q, want %q", agent1.Name, "test-agent")
	}
	if agent1.TasksCompleted != 0 {
		t.Errorf("agent1.TasksCompleted = %d, want 0", agent1.TasksCompleted)
	}

	// Create the same agent again — should be idempotent.
	createResult2 := sendStorage(t, transport, "create", map[string]any{
		"entity": "agents",
		"body": map[string]any{
			"name": "test-agent",
			"type": "autonomous",
		},
	})

	var agent2 model.Agent
	if err := json.Unmarshal(createResult2, &agent2); err != nil {
		t.Fatalf("unmarshal agent2: %v", err)
	}
	if agent2.ID != agent1.ID {
		t.Errorf("idempotent create returned different ID: %q vs %q", agent2.ID, agent1.ID)
	}
}

func TestStorageHandler_Agent_IncrementTasksCompleted(t *testing.T) {
	transport, store, _ := setupAppendOnlyTest(t)
	ctx := context.Background()

	// Create agent first.
	agent, err := store.GetOrCreateAgent(ctx, "inc-agent")
	if err != nil {
		t.Fatalf("create agent: %v", err)
	}
	if agent.TasksCompleted != 0 {
		t.Fatalf("initial tasks_completed = %d, want 0", agent.TasksCompleted)
	}

	// Increment via update handler (as the adapter does).
	sendStorage(t, transport, "update", map[string]any{
		"entity": "agents",
		"id":     agent.ID,
		"body": map[string]any{
			"tasks_completed": 1,
		},
	})

	// Verify the count increased.
	updated, err := store.GetAgent(ctx, "inc-agent")
	if err != nil {
		t.Fatalf("get agent after increment: %v", err)
	}
	if updated.TasksCompleted != 1 {
		t.Errorf("tasks_completed after first increment = %d, want 1", updated.TasksCompleted)
	}

	// Increment again.
	sendStorage(t, transport, "update", map[string]any{
		"entity": "agents",
		"id":     agent.ID,
		"body": map[string]any{
			"tasks_completed": 2,
		},
	})

	updated2, err := store.GetAgent(ctx, "inc-agent")
	if err != nil {
		t.Fatalf("get agent after second increment: %v", err)
	}
	if updated2.TasksCompleted != 2 {
		t.Errorf("tasks_completed after second increment = %d, want 2", updated2.TasksCompleted)
	}
}

func TestStorageHandler_Agent_UpdateLastSeen(t *testing.T) {
	transport, store, _ := setupAppendOnlyTest(t)
	ctx := context.Background()

	// Create agent first.
	agent, err := store.GetOrCreateAgent(ctx, "seen-agent")
	if err != nil {
		t.Fatalf("create agent: %v", err)
	}
	originalLastSeen := agent.LastSeen

	// Update last_seen via handler.
	sendStorage(t, transport, "update", map[string]any{
		"entity": "agents",
		"id":     agent.ID,
		"body": map[string]any{
			"last_seen": "now",
		},
	})

	updated, err := store.GetAgent(ctx, "seen-agent")
	if err != nil {
		t.Fatalf("get agent after update: %v", err)
	}
	// last_seen should be >= original (may be equal if fast enough).
	if updated.LastSeen.Before(originalLastSeen) {
		t.Errorf("last_seen went backwards: %v -> %v", originalLastSeen, updated.LastSeen)
	}
}

func TestStorageHandler_Agent_ListAll(t *testing.T) {
	transport, store, _ := setupAppendOnlyTest(t)
	ctx := context.Background()

	// Create two agents.
	if _, err := store.GetOrCreateAgent(ctx, "agent-a"); err != nil {
		t.Fatalf("create agent-a: %v", err)
	}
	if _, err := store.GetOrCreateAgent(ctx, "agent-b"); err != nil {
		t.Fatalf("create agent-b: %v", err)
	}

	// List all agents.
	listResult := sendStorage(t, transport, "list", map[string]any{
		"entity": "agents",
	})

	var listEnvelope struct {
		Data []model.Agent `json:"data"`
	}
	if err := json.Unmarshal(listResult, &listEnvelope); err != nil {
		t.Fatalf("unmarshal list agents: %v", err)
	}
	if len(listEnvelope.Data) < 2 {
		t.Errorf("list returned %d agents, want >= 2", len(listEnvelope.Data))
	}
}

func TestStorageHandler_Agent_ListByName(t *testing.T) {
	transport, store, _ := setupAppendOnlyTest(t)
	ctx := context.Background()

	// Create an agent.
	if _, err := store.GetOrCreateAgent(ctx, "findme"); err != nil {
		t.Fatalf("create agent: %v", err)
	}

	// List with name filter (used by the adapter's GetAgent method).
	listResult := sendStorage(t, transport, "list", map[string]any{
		"entity": "agents",
		"filter": map[string]any{
			"name": "findme",
		},
	})

	var listEnvelope struct {
		Data []model.Agent `json:"data"`
	}
	if err := json.Unmarshal(listResult, &listEnvelope); err != nil {
		t.Fatalf("unmarshal list agents: %v", err)
	}
	if len(listEnvelope.Data) != 1 {
		t.Fatalf("list by name returned %d agents, want 1", len(listEnvelope.Data))
	}
	if listEnvelope.Data[0].Name != "findme" {
		t.Errorf("agent name = %q, want %q", listEnvelope.Data[0].Name, "findme")
	}
}

func TestStorageHandler_Agent_GetByID(t *testing.T) {
	transport, store, _ := setupAppendOnlyTest(t)
	ctx := context.Background()

	agent, err := store.GetOrCreateAgent(ctx, "get-agent")
	if err != nil {
		t.Fatalf("create agent: %v", err)
	}

	// Get agent by ID via the "get" handler.
	getResult := sendStorage(t, transport, "get", map[string]any{
		"entity": "agents",
		"id":     agent.ID,
	})

	var got model.Agent
	if err := json.Unmarshal(getResult, &got); err != nil {
		t.Fatalf("unmarshal get agent: %v", err)
	}
	if got.Name != "get-agent" {
		t.Errorf("got agent name = %q, want %q", got.Name, "get-agent")
	}
}

func TestStorageHandler_Agent_GetMissingByIDReturnsNotFound(t *testing.T) {
	transport, _, _ := setupAppendOnlyTest(t)

	pe := sendStorageErr(t, transport, "get", map[string]any{
		"entity": "agents",
		"id":     "missing-agent",
	})
	if pe.Code != "NOT_FOUND" {
		t.Fatalf("error code = %q, want NOT_FOUND", pe.Code)
	}
}

func TestStorageHandler_Agent_ListMissingByNameReturnsNotFound(t *testing.T) {
	transport, _, _ := setupAppendOnlyTest(t)

	pe := sendStorageErr(t, transport, "list", map[string]any{
		"entity": "agents",
		"filter": map[string]any{
			"name": "missing-agent",
		},
	})
	if pe.Code != "NOT_FOUND" {
		t.Fatalf("error code = %q, want NOT_FOUND", pe.Code)
	}
}

func TestStorageHandler_Agent_CreateMissingName(t *testing.T) {
	transport, _, _ := setupAppendOnlyTest(t)

	raw, _ := json.Marshal(map[string]any{
		"entity": "agents",
		"body": map[string]any{
			"type": "autonomous",
		},
	})

	req := &Request{
		Type:      TypeRequest,
		Component: "storage",
		Method:    "create",
		Params:    raw,
		RequestID: "test-no-name",
	}

	_, err := transport.Send(context.Background(), req)
	if err == nil {
		t.Fatal("expected error for create agents without name")
	}
	pe, ok := err.(*ProtocolError)
	if !ok {
		t.Fatalf("expected ProtocolError, got %T", err)
	}
	if pe.Code != "INVALID_PARAMS" {
		t.Errorf("error code = %q, want INVALID_PARAMS", pe.Code)
	}
}
