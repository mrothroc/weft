package embeddedstorage

import (
	"context"
	"encoding/json"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

// setupDepTest creates prerequisite data (project, 3 tasks, 3 releases)
// for dependency handler tests.
func setupDepTest(t *testing.T) (transport *EmbeddedTransport, taskA, taskB, taskC, relA, relB, relC string) {
	t.Helper()

	store, err := sqlite.New(t.TempDir()+"/test.db", t.TempDir(), false)
	if err != nil {
		t.Fatalf("create SQLiteStore: %v", err)
	}
	t.Cleanup(func() { store.Close() })

	transport = NewEmbeddedTransport()
	if err := RegisterBuiltinStorage(transport, store); err != nil {
		t.Fatalf("RegisterBuiltinStorage: %v", err)
	}

	ctx := context.Background()

	project, err := store.CreateProject(ctx, model.CreateProject{Name: "Dep Test"})
	if err != nil {
		t.Fatalf("create project: %v", err)
	}

	ta, err := store.CreateTask(ctx, model.CreateTask{Title: "Task A", ProjectID: project.ID})
	if err != nil {
		t.Fatalf("create task A: %v", err)
	}
	tb, err := store.CreateTask(ctx, model.CreateTask{Title: "Task B", ProjectID: project.ID})
	if err != nil {
		t.Fatalf("create task B: %v", err)
	}
	tc, err := store.CreateTask(ctx, model.CreateTask{Title: "Task C", ProjectID: project.ID})
	if err != nil {
		t.Fatalf("create task C: %v", err)
	}

	ra, err := store.CreateRelease(ctx, model.CreateRelease{Name: "Release A", ProjectID: project.ID})
	if err != nil {
		t.Fatalf("create release A: %v", err)
	}
	rb, err := store.CreateRelease(ctx, model.CreateRelease{Name: "Release B", ProjectID: project.ID})
	if err != nil {
		t.Fatalf("create release B: %v", err)
	}
	rc, err := store.CreateRelease(ctx, model.CreateRelease{Name: "Release C", ProjectID: project.ID})
	if err != nil {
		t.Fatalf("create release C: %v", err)
	}

	return transport, ta.ID, tb.ID, tc.ID, ra.ID, rb.ID, rc.ID
}

// sendDepStorage sends a storage protocol request and returns the raw result.
// Fails the test on error.
func sendDepStorage(t *testing.T, transport *EmbeddedTransport, method string, params any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(params)
	if err != nil {
		t.Fatalf("marshal params: %v", err)
	}
	req := &Request{
		Type:      TypeRequest,
		Component: "storage",
		Method:    method,
		Params:    raw,
		RequestID: "test-" + method,
	}
	resp, err := transport.Send(context.Background(), req)
	if err != nil {
		t.Fatalf("send %s: %v", method, err)
	}
	return resp.Result
}

// --- Task Dependency Tests ---

func TestStorageHandler_TaskDependency_CreateAndList(t *testing.T) {
	tr, taskA, taskB, _, _, _, _ := setupDepTest(t)

	// Create dependency: Task A depends on Task B.
	createResult := sendDepStorage(t, tr, "create", map[string]any{
		"entity": "task_dependencies",
		"body": map[string]string{
			"task_id":            taskA,
			"depends_on_task_id": taskB,
		},
	})

	var dep model.TaskDependency
	if err := json.Unmarshal(createResult, &dep); err != nil {
		t.Fatalf("unmarshal created dep: %v", err)
	}
	if dep.ID == "" {
		t.Error("created dependency has empty ID")
	}
	if dep.TaskID != taskA {
		t.Errorf("TaskID: got %q, want %q", dep.TaskID, taskA)
	}
	if dep.DependsOnTaskID != taskB {
		t.Errorf("DependsOnTaskID: got %q, want %q", dep.DependsOnTaskID, taskB)
	}

	// List with TaskID filter (blocked_by direction).
	listResult := sendDepStorage(t, tr, "list", map[string]any{
		"entity": "task_dependencies",
		"filter": storage.TaskDependencyFilter{TaskID: taskA},
	})
	var listEnvelope struct {
		Data []model.TaskDependency `json:"data"`
	}
	if err := json.Unmarshal(listResult, &listEnvelope); err != nil {
		t.Fatalf("unmarshal list: %v", err)
	}
	if len(listEnvelope.Data) != 1 {
		t.Fatalf("blocked_by: expected 1, got %d", len(listEnvelope.Data))
	}
	if listEnvelope.Data[0].ID != dep.ID {
		t.Errorf("listed dep ID mismatch: got %q, want %q", listEnvelope.Data[0].ID, dep.ID)
	}

	// List with DependsOnTaskID filter (blocks direction).
	listResult2 := sendDepStorage(t, tr, "list", map[string]any{
		"entity": "task_dependencies",
		"filter": storage.TaskDependencyFilter{DependsOnTaskID: taskB},
	})
	if err := json.Unmarshal(listResult2, &listEnvelope); err != nil {
		t.Fatalf("unmarshal list blocks: %v", err)
	}
	if len(listEnvelope.Data) != 1 {
		t.Fatalf("blocks: expected 1, got %d", len(listEnvelope.Data))
	}

	// List with no filter (all direction).
	listResult3 := sendDepStorage(t, tr, "list", map[string]any{
		"entity": "task_dependencies",
		"filter": storage.TaskDependencyFilter{},
	})
	if err := json.Unmarshal(listResult3, &listEnvelope); err != nil {
		t.Fatalf("unmarshal list all: %v", err)
	}
	if len(listEnvelope.Data) != 1 {
		t.Fatalf("all: expected 1, got %d", len(listEnvelope.Data))
	}
}

func TestStorageHandler_TaskDependency_Delete(t *testing.T) {
	tr, taskA, taskB, _, _, _, _ := setupDepTest(t)

	createResult := sendDepStorage(t, tr, "create", map[string]any{
		"entity": "task_dependencies",
		"body": map[string]string{
			"task_id":            taskA,
			"depends_on_task_id": taskB,
		},
	})
	var dep model.TaskDependency
	if err := json.Unmarshal(createResult, &dep); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	// Delete.
	sendDepStorage(t, tr, "delete", map[string]any{
		"entity": "task_dependencies",
		"id":     dep.ID,
	})

	// Verify deleted.
	listResult := sendDepStorage(t, tr, "list", map[string]any{
		"entity": "task_dependencies",
		"filter": storage.TaskDependencyFilter{TaskID: taskA},
	})
	var listEnvelope struct {
		Data []model.TaskDependency `json:"data"`
	}
	if err := json.Unmarshal(listResult, &listEnvelope); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(listEnvelope.Data) != 0 {
		t.Errorf("expected 0 after delete, got %d", len(listEnvelope.Data))
	}
}

func TestStorageHandler_TaskDependency_CycleDetection(t *testing.T) {
	tr, taskA, taskB, taskC, _, _, _ := setupDepTest(t)

	// Create chain: A -> B -> C.
	sendDepStorage(t, tr, "create", map[string]any{
		"entity": "task_dependencies",
		"body": map[string]string{
			"task_id":            taskA,
			"depends_on_task_id": taskB,
		},
	})
	sendDepStorage(t, tr, "create", map[string]any{
		"entity": "task_dependencies",
		"body": map[string]string{
			"task_id":            taskB,
			"depends_on_task_id": taskC,
		},
	})

	// C -> A would create a cycle (A->B->C->A).
	cycleResult := sendDepStorage(t, tr, "check_cycle", map[string]any{
		"entity":             "task_dependencies",
		"task_id":            taskC,
		"depends_on_task_id": taskA,
	})
	var result struct {
		HasCycle bool `json:"has_cycle"`
	}
	if err := json.Unmarshal(cycleResult, &result); err != nil {
		t.Fatalf("unmarshal cycle: %v", err)
	}
	if !result.HasCycle {
		t.Error("expected has_cycle=true for C->A (creates A->B->C->A), got false")
	}

	// A -> C would NOT create a cycle (same direction).
	noCycleResult := sendDepStorage(t, tr, "check_cycle", map[string]any{
		"entity":             "task_dependencies",
		"task_id":            taskA,
		"depends_on_task_id": taskC,
	})
	if err := json.Unmarshal(noCycleResult, &result); err != nil {
		t.Fatalf("unmarshal no-cycle: %v", err)
	}
	if result.HasCycle {
		t.Error("expected has_cycle=false for A->C, got true")
	}
}

// --- Release Dependency Tests ---

func TestStorageHandler_ReleaseDependency_CreateAndList(t *testing.T) {
	tr, _, _, _, relA, relB, _ := setupDepTest(t)

	// Create dependency: Release A depends on Release B.
	createResult := sendDepStorage(t, tr, "create", map[string]any{
		"entity": "release_dependencies",
		"body": map[string]string{
			"release_id":            relA,
			"depends_on_release_id": relB,
		},
	})

	var dep model.ReleaseDependency
	if err := json.Unmarshal(createResult, &dep); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if dep.ID == "" {
		t.Error("created dependency has empty ID")
	}
	if dep.ReleaseID != relA {
		t.Errorf("ReleaseID: got %q, want %q", dep.ReleaseID, relA)
	}
	if dep.DependsOnReleaseID != relB {
		t.Errorf("DependsOnReleaseID: got %q, want %q", dep.DependsOnReleaseID, relB)
	}

	// List with ReleaseID filter (blocked_by).
	listResult := sendDepStorage(t, tr, "list", map[string]any{
		"entity": "release_dependencies",
		"filter": storage.ReleaseDependencyFilter{ReleaseID: relA},
	})
	var listEnvelope struct {
		Data []model.ReleaseDependency `json:"data"`
	}
	if err := json.Unmarshal(listResult, &listEnvelope); err != nil {
		t.Fatalf("unmarshal list: %v", err)
	}
	if len(listEnvelope.Data) != 1 {
		t.Fatalf("blocked_by: expected 1, got %d", len(listEnvelope.Data))
	}

	// List with DependsOnReleaseID filter (blocks).
	listResult2 := sendDepStorage(t, tr, "list", map[string]any{
		"entity": "release_dependencies",
		"filter": storage.ReleaseDependencyFilter{DependsOnReleaseID: relB},
	})
	if err := json.Unmarshal(listResult2, &listEnvelope); err != nil {
		t.Fatalf("unmarshal list blocks: %v", err)
	}
	if len(listEnvelope.Data) != 1 {
		t.Fatalf("blocks: expected 1, got %d", len(listEnvelope.Data))
	}
}

func TestStorageHandler_ReleaseDependency_Delete(t *testing.T) {
	tr, _, _, _, relA, relB, _ := setupDepTest(t)

	createResult := sendDepStorage(t, tr, "create", map[string]any{
		"entity": "release_dependencies",
		"body": map[string]string{
			"release_id":            relA,
			"depends_on_release_id": relB,
		},
	})
	var dep model.ReleaseDependency
	if err := json.Unmarshal(createResult, &dep); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	sendDepStorage(t, tr, "delete", map[string]any{
		"entity": "release_dependencies",
		"id":     dep.ID,
	})

	listResult := sendDepStorage(t, tr, "list", map[string]any{
		"entity": "release_dependencies",
		"filter": storage.ReleaseDependencyFilter{ReleaseID: relA},
	})
	var listEnvelope struct {
		Data []model.ReleaseDependency `json:"data"`
	}
	if err := json.Unmarshal(listResult, &listEnvelope); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(listEnvelope.Data) != 0 {
		t.Errorf("expected 0 after delete, got %d", len(listEnvelope.Data))
	}
}

func TestStorageHandler_ReleaseDependency_CycleDetection(t *testing.T) {
	tr, _, _, _, relA, relB, relC := setupDepTest(t)

	// Create chain: A -> B -> C.
	sendDepStorage(t, tr, "create", map[string]any{
		"entity": "release_dependencies",
		"body": map[string]string{
			"release_id":            relA,
			"depends_on_release_id": relB,
		},
	})
	sendDepStorage(t, tr, "create", map[string]any{
		"entity": "release_dependencies",
		"body": map[string]string{
			"release_id":            relB,
			"depends_on_release_id": relC,
		},
	})

	// C -> A would create a cycle.
	cycleResult := sendDepStorage(t, tr, "check_cycle", map[string]any{
		"entity":                "release_dependencies",
		"release_id":            relC,
		"depends_on_release_id": relA,
	})
	var result struct {
		HasCycle bool `json:"has_cycle"`
	}
	if err := json.Unmarshal(cycleResult, &result); err != nil {
		t.Fatalf("unmarshal cycle: %v", err)
	}
	if !result.HasCycle {
		t.Error("expected has_cycle=true for C->A, got false")
	}

	// A -> C would NOT create a cycle.
	noCycleResult := sendDepStorage(t, tr, "check_cycle", map[string]any{
		"entity":                "release_dependencies",
		"release_id":            relA,
		"depends_on_release_id": relC,
	})
	if err := json.Unmarshal(noCycleResult, &result); err != nil {
		t.Fatalf("unmarshal no-cycle: %v", err)
	}
	if result.HasCycle {
		t.Error("expected has_cycle=false for A->C, got true")
	}
}
