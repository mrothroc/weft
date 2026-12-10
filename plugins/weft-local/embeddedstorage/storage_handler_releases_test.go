package embeddedstorage

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	plugin "wefthq.dev/weft/internal/plugin"
	designgate "wefthq.dev/weft/plugins/weft-local/gates/design"
	"wefthq.dev/weft/plugins/weft-local/internal/designapproval"
	"wefthq.dev/weft/plugins/weft-local/internal/designtransition"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

// newTestTransport creates an EmbeddedTransport backed by an in-memory SQLite
// store with all builtin storage handlers registered. Returns the transport,
// the store, and a pre-created project ID for FK-constrained entities.
//
// Shared helper used by storage handler tests across multiple files.
func newTestTransport(t *testing.T) (*EmbeddedTransport, storage.Store, string) {
	t.Helper()
	store, err := sqlite.New(t.TempDir()+"/test.db", t.TempDir(), false)
	if err != nil {
		t.Fatalf("create store: %v", err)
	}
	t.Cleanup(func() { store.Close() })

	transport := NewEmbeddedTransport()
	if err := RegisterBuiltinStorage(transport, store); err != nil {
		t.Fatalf("RegisterBuiltinStorage: %v", err)
	}

	proj, err := store.CreateProject(context.Background(), model.CreateProject{
		Name: "test-project",
	})
	if err != nil {
		t.Fatalf("create project: %v", err)
	}

	return transport, store, proj.ID
}

// sendStorage sends a storage protocol request and returns the raw result.
// It fails the test if the request returns an error.
//
// Shared helper used by storage handler tests across multiple files.
func sendStorage(t *testing.T, transport *EmbeddedTransport, method string, params any) json.RawMessage {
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

// sendStorageErr sends a storage protocol request and expects a ProtocolError.
// It fails the test if the request succeeds or returns a non-ProtocolError.
//
// Shared helper used by storage handler tests across multiple files.
func sendStorageErr(t *testing.T, transport *EmbeddedTransport, method string, params any) *ProtocolError {
	t.Helper()
	paramBytes, err := json.Marshal(params)
	if err != nil {
		t.Fatalf("marshal params: %v", err)
	}
	req := &Request{
		Type:      TypeRequest,
		Component: "storage",
		Method:    method,
		Params:    paramBytes,
		RequestID: "test-" + method,
	}
	_, err = transport.Send(context.Background(), req)
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	var pe *ProtocolError
	if !errors.As(err, &pe) {
		t.Fatalf("expected ProtocolError, got %T: %v", err, err)
	}
	return pe
}

// --- Release CRUD round-trip ---

func TestStorageHandler_ReleaseLifecycleEdges(t *testing.T) {
	for _, tc := range []struct {
		name, from, to string
		wantUndefined  bool
	}{
		{name: "undefined", from: "cancelled", to: "archived", wantUndefined: true},
		{name: "ungated", from: "cancelled", to: "planned"},
		{name: "universal", from: "planned", to: "cancelled"},
		{name: "universal_from_terminal", from: "deployed", to: "cancelled"},
		{name: "same_status", from: "cancelled", to: "cancelled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			transport, store, projectID := newTestTransport(t)
			release, err := store.CreateRelease(t.Context(), model.CreateRelease{
				ProjectID: projectID, Name: "v1", Status: tc.from,
			})
			if err != nil {
				t.Fatalf("create release: %v", err)
			}
			_, updateErr := sendStorageRequest(t, transport, "update", plugin.EntityRequest{
				Entity: "releases",
				ID:     release.ID,
				Body:   model.UpdateRelease{Status: &tc.to},
			})
			current, err := store.GetRelease(t.Context(), release.ID)
			if err != nil {
				t.Fatalf("read release after update: %v", err)
			}
			if tc.wantUndefined {
				if updateErr == nil {
					t.Fatalf("undefined transition %s -> %s was accepted and release status is %q", tc.from, tc.to, current.Status)
				}
				var protocolErr *ProtocolError
				if !errors.As(updateErr, &protocolErr) || protocolErr.Code != "UNDEFINED_TRANSITION" ||
					!strings.Contains(protocolErr.Message, tc.from+" -> "+tc.to) {
					t.Fatalf("want UNDEFINED_TRANSITION naming %s -> %s, got %v", tc.from, tc.to, updateErr)
				}
				if current.Status != tc.from {
					t.Fatalf("release status after refusal = %q, want %q", current.Status, tc.from)
				}
				return
			}
			if updateErr != nil || current.Status != tc.to {
				t.Fatalf("update %s -> %s: status = %q, error = %v", tc.from, tc.to, current.Status, updateErr)
			}
		})
	}
}

func TestStorageHandler_Release(t *testing.T) {
	transport, _, projectID := newTestTransport(t)

	// CREATE
	var created model.Release
	result, err := sendStorageRequest(t, transport, "create", plugin.EntityRequest{
		Entity: "releases",
		Body: model.CreateRelease{
			ProjectID:   projectID,
			Name:        "v1.0.0",
			Description: "first release",
			Status:      "planned",
		},
	})
	if err != nil {
		t.Fatalf("create release: %v", err)
	}
	if err := json.Unmarshal(result, &created); err != nil {
		t.Fatalf("unmarshal created release: %v", err)
	}
	if created.ID == "" {
		t.Fatal("created release has empty ID")
	}
	if created.Name != "v1.0.0" {
		t.Errorf("name = %q, want %q", created.Name, "v1.0.0")
	}

	// GET
	var got model.Release
	result, err = sendStorageRequest(t, transport, "get", plugin.EntityRequest{
		Entity: "releases",
		ID:     created.ID,
	})
	if err != nil {
		t.Fatalf("get release: %v", err)
	}
	if err := json.Unmarshal(result, &got); err != nil {
		t.Fatalf("unmarshal get release: %v", err)
	}
	if got.ID != created.ID {
		t.Errorf("got ID = %q, want %q", got.ID, created.ID)
	}

	// LIST
	result, err = sendStorageRequest(t, transport, "list", plugin.EntityRequest{
		Entity: "releases",
		Filter: storage.ReleaseFilter{ProjectID: projectID},
	})
	if err != nil {
		t.Fatalf("list releases: %v", err)
	}
	var listEnvelope struct {
		Data []model.Release `json:"data"`
	}
	if err := json.Unmarshal(result, &listEnvelope); err != nil {
		t.Fatalf("unmarshal list releases: %v", err)
	}
	if len(listEnvelope.Data) != 1 {
		t.Fatalf("list releases count = %d, want 1", len(listEnvelope.Data))
	}
	if listEnvelope.Data[0].Name != "v1.0.0" {
		t.Errorf("listed name = %q, want %q", listEnvelope.Data[0].Name, "v1.0.0")
	}

	// UPDATE
	newName := "v1.0.1"
	var updated model.Release
	result, err = sendStorageRequest(t, transport, "update", plugin.EntityRequest{
		Entity: "releases",
		ID:     created.ID,
		Body:   model.UpdateRelease{Name: &newName},
	})
	if err != nil {
		t.Fatalf("update release: %v", err)
	}
	if err := json.Unmarshal(result, &updated); err != nil {
		t.Fatalf("unmarshal updated release: %v", err)
	}
	if updated.Name != newName {
		t.Errorf("updated name = %q, want %q", updated.Name, newName)
	}

	// DELETE
	_, err = sendStorageRequest(t, transport, "delete", plugin.EntityRequest{
		Entity: "releases",
		ID:     created.ID,
	})
	if err != nil {
		t.Fatalf("delete release: %v", err)
	}

	// Verify deleted — list should return empty.
	result, err = sendStorageRequest(t, transport, "list", plugin.EntityRequest{
		Entity: "releases",
		Filter: storage.ReleaseFilter{ProjectID: projectID},
	})
	if err != nil {
		t.Fatalf("list releases after delete: %v", err)
	}
	var listEnvelope2 struct {
		Data []model.Release `json:"data"`
	}
	if err := json.Unmarshal(result, &listEnvelope2); err != nil {
		t.Fatalf("unmarshal list releases after delete: %v", err)
	}
	if len(listEnvelope2.Data) != 0 {
		t.Errorf("list releases after delete count = %d, want 0", len(listEnvelope2.Data))
	}
}

func TestStorageHandler_Release_MissingID(t *testing.T) {
	transport, _, _ := newTestTransport(t)

	pe := sendStorageErr(t, transport, "get", plugin.EntityRequest{
		Entity: "releases",
	})
	if pe.Code != "INVALID_PARAMS" {
		t.Errorf("expected INVALID_PARAMS, got %q", pe.Code)
	}
}

func TestStorageHandler_Release_DuplicateReturnsConflict(t *testing.T) {
	transport, _, projectID := newTestTransport(t)

	payload := plugin.EntityRequest{
		Entity: "releases",
		Body: model.CreateRelease{
			ProjectID: projectID,
			Name:      "v1.0.0",
			Status:    "planned",
		},
	}
	if _, err := sendStorageRequest(t, transport, "create", payload); err != nil {
		t.Fatalf("first create release: %v", err)
	}

	pe := sendStorageErr(t, transport, "create", payload)
	if pe.Code != "CONFLICT" {
		t.Fatalf("error code = %q, want CONFLICT", pe.Code)
	}
}

// --- Task CRUD + BatchUpdate ---

func TestStorageHandler_Task(t *testing.T) {
	transport, _, projectID := newTestTransport(t)

	// Create 3 tasks.
	var taskIDs []string
	for i, title := range []string{"Task A", "Task B", "Task C"} {
		result, err := sendStorageRequest(t, transport, "create", plugin.EntityRequest{
			Entity: "tasks",
			Body: model.CreateTask{
				ProjectID: projectID,
				Title:     title,
				Priority:  "medium",
			},
		})
		if err != nil {
			t.Fatalf("create task %d: %v", i, err)
		}
		var task model.Task
		if err := json.Unmarshal(result, &task); err != nil {
			t.Fatalf("unmarshal created task %d: %v", i, err)
		}
		if task.ID == "" {
			t.Fatalf("task %d has empty ID", i)
		}
		if task.Title != title {
			t.Errorf("task %d title = %q, want %q", i, task.Title, title)
		}
		taskIDs = append(taskIDs, task.ID)
	}

	// GET
	var gotTask model.Task
	result, err := sendStorageRequest(t, transport, "get", plugin.EntityRequest{
		Entity: "tasks",
		ID:     taskIDs[0],
	})
	if err != nil {
		t.Fatalf("get task: %v", err)
	}
	if err := json.Unmarshal(result, &gotTask); err != nil {
		t.Fatalf("unmarshal get task: %v", err)
	}
	if gotTask.Title != "Task A" {
		t.Errorf("get task title = %q, want %q", gotTask.Title, "Task A")
	}

	// UPDATE
	newTitle := "Task A Updated"
	var updatedTask model.Task
	result, err = sendStorageRequest(t, transport, "update", plugin.EntityRequest{
		Entity: "tasks",
		ID:     taskIDs[0],
		Body:   model.UpdateTaskData{Title: &newTitle},
	})
	if err != nil {
		t.Fatalf("update task: %v", err)
	}
	if err := json.Unmarshal(result, &updatedTask); err != nil {
		t.Fatalf("unmarshal updated task: %v", err)
	}
	if updatedTask.Title != newTitle {
		t.Errorf("updated title = %q, want %q", updatedTask.Title, newTitle)
	}

	// LIST
	result, err = sendStorageRequest(t, transport, "list", plugin.EntityRequest{
		Entity: "tasks",
		Filter: storage.TaskFilter{ProjectID: projectID},
	})
	if err != nil {
		t.Fatalf("list tasks: %v", err)
	}
	var listEnvelope struct {
		Data []model.Task `json:"data"`
	}
	if err := json.Unmarshal(result, &listEnvelope); err != nil {
		t.Fatalf("unmarshal list tasks: %v", err)
	}
	if len(listEnvelope.Data) != 3 {
		t.Fatalf("list tasks count = %d, want 3", len(listEnvelope.Data))
	}

	// BATCH UPDATE: change all tasks in this project to priority "high".
	newPriority := "high"
	result, err = sendStorageRequest(t, transport, "batch_update", map[string]any{
		"entity": "tasks",
		"filter": model.BatchTaskFilter{ProjectID: projectID},
		"update": model.BatchTaskUpdate{Priority: &newPriority},
	})
	if err != nil {
		t.Fatalf("batch update tasks: %v", err)
	}
	var batchResult struct {
		Affected int `json:"affected"`
	}
	if err := json.Unmarshal(result, &batchResult); err != nil {
		t.Fatalf("unmarshal batch update result: %v", err)
	}
	if batchResult.Affected != 3 {
		t.Errorf("batch update affected = %d, want 3", batchResult.Affected)
	}

	// Verify batch update by listing and checking priorities.
	result, err = sendStorageRequest(t, transport, "list", plugin.EntityRequest{
		Entity: "tasks",
		Filter: storage.TaskFilter{ProjectID: projectID},
	})
	if err != nil {
		t.Fatalf("list tasks after batch: %v", err)
	}
	var listEnvelope2 struct {
		Data []model.Task `json:"data"`
	}
	if err := json.Unmarshal(result, &listEnvelope2); err != nil {
		t.Fatalf("unmarshal list tasks after batch: %v", err)
	}
	for _, task := range listEnvelope2.Data {
		if task.Priority != "high" {
			t.Errorf("task %s priority = %q, want %q after batch update", task.ID, task.Priority, "high")
		}
	}

	// DELETE
	_, err = sendStorageRequest(t, transport, "delete", plugin.EntityRequest{
		Entity: "tasks",
		ID:     taskIDs[0],
	})
	if err != nil {
		t.Fatalf("delete task: %v", err)
	}

	// Verify deleted — list should return 2.
	result, err = sendStorageRequest(t, transport, "list", plugin.EntityRequest{
		Entity: "tasks",
		Filter: storage.TaskFilter{ProjectID: projectID},
	})
	if err != nil {
		t.Fatalf("list tasks after delete: %v", err)
	}
	var listEnvelope3 struct {
		Data []model.Task `json:"data"`
	}
	if err := json.Unmarshal(result, &listEnvelope3); err != nil {
		t.Fatalf("unmarshal list tasks after delete: %v", err)
	}
	if len(listEnvelope3.Data) != 2 {
		t.Errorf("list tasks after delete count = %d, want 2", len(listEnvelope3.Data))
	}
}

// TestStorageHandler_BatchUpdate_IDsShortCircuit pins an earlier fix
// at the IPC bridge boundary. When the host's
// shared batchupdate runner has captured row IDs for the post-status
// data-update step, the storage handler must route directly to
// store.BatchUpdateTasks instead of re-entering the plugin
// TaskService.BatchUpdate path (which drops Filter.IDs and would
// reject the call as "empty filter"). Without the short-circuit,
// plugin-backed host BatchUpdate calls transition rows but then drop
// the data update, leaving rows status-updated but data-unchanged.
//
// Scenario: 3 tasks in two different statuses (todo, blocked). Send a
// batch_update with Filter.IDs naming all 3 and Update.Priority=high
// (no Status — this is the post-transition data-update shape the
// runner produces). All 3 must end up priority=high regardless of
// their current status.
func TestStorageHandler_BatchUpdate_IDsShortCircuit(t *testing.T) {
	transport, store, projectID := newTestTransport(t)
	ctx := context.Background()

	t1, err := store.CreateTask(ctx, model.CreateTask{ProjectID: projectID, Title: "T1"})
	if err != nil {
		t.Fatalf("CreateTask t1: %v", err)
	}
	t2, err := store.CreateTask(ctx, model.CreateTask{ProjectID: projectID, Title: "T2"})
	if err != nil {
		t.Fatalf("CreateTask t2: %v", err)
	}
	t3, err := store.CreateTask(ctx, model.CreateTask{ProjectID: projectID, Title: "T3"})
	if err != nil {
		t.Fatalf("CreateTask t3: %v", err)
	}

	high := "high"
	result, err := sendStorageRequest(t, transport, "batch_update", map[string]any{
		"entity": "tasks",
		"filter": model.BatchTaskFilter{
			IDs: []string{t1.ID, t2.ID, t3.ID},
		},
		"update": model.BatchTaskUpdate{Priority: &high},
	})
	if err != nil {
		t.Fatalf("batch_update with IDs filter: %v", err)
	}
	var batchResult struct {
		Affected int `json:"affected"`
	}
	if err := json.Unmarshal(result, &batchResult); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if batchResult.Affected != 3 {
		t.Errorf("affected = %d, want 3", batchResult.Affected)
	}

	// Verify all 3 rows got priority=high.
	for _, id := range []string{t1.ID, t2.ID, t3.ID} {
		got, err := store.GetTask(ctx, id)
		if err != nil {
			t.Fatalf("GetTask %s: %v", id, err)
		}
		if got.Priority != "high" {
			t.Errorf("task %s priority = %q, want high", id, got.Priority)
		}
	}
}

// --- Design CRUD + GetDesignByTaskID ---

func TestStorageHandler_Design(t *testing.T) {
	transport, store, projectID := newTestTransport(t)

	// Create a task (designs require a task_id).
	task, err := store.CreateTask(context.Background(), model.CreateTask{
		ProjectID: projectID,
		Title:     "Design Test Task",
	})
	if err != nil {
		t.Fatalf("create task: %v", err)
	}

	// CREATE
	var created model.Design
	result, err := sendStorageRequest(t, transport, "create", plugin.EntityRequest{
		Entity: "designs",
		Body: model.CreateDesign{
			TaskID:  task.ID,
			Content: `{"problem_analysis": "test"}`,
		},
	})
	if err != nil {
		t.Fatalf("create design: %v", err)
	}
	if err := json.Unmarshal(result, &created); err != nil {
		t.Fatalf("unmarshal created design: %v", err)
	}
	if created.ID == "" {
		t.Fatal("created design has empty ID")
	}
	if created.TaskID != task.ID {
		t.Errorf("design task_id = %q, want %q", created.TaskID, task.ID)
	}

	// GET by ID
	var got model.Design
	result, err = sendStorageRequest(t, transport, "get", plugin.EntityRequest{
		Entity: "designs",
		ID:     created.ID,
	})
	if err != nil {
		t.Fatalf("get design: %v", err)
	}
	if err := json.Unmarshal(result, &got); err != nil {
		t.Fatalf("unmarshal get design: %v", err)
	}
	if got.ID != created.ID {
		t.Errorf("get design ID = %q, want %q", got.ID, created.ID)
	}

	// GetDesignByTaskID (get with filter.task_id instead of id)
	var gotByTask model.Design
	result, err = sendStorageRequest(t, transport, "get", plugin.EntityRequest{
		Entity: "designs",
		Filter: map[string]string{"task_id": task.ID},
	})
	if err != nil {
		t.Fatalf("get design by task_id: %v", err)
	}
	if err := json.Unmarshal(result, &gotByTask); err != nil {
		t.Fatalf("unmarshal get design by task_id: %v", err)
	}
	if gotByTask.ID != created.ID {
		t.Errorf("get design by task_id ID = %q, want %q", gotByTask.ID, created.ID)
	}
	if gotByTask.TaskID != task.ID {
		t.Errorf("get design by task_id task_id = %q, want %q", gotByTask.TaskID, task.ID)
	}

	// UPDATE
	newContent := `{"problem_analysis": "updated"}`
	var updated model.Design
	result, err = sendStorageRequest(t, transport, "update", plugin.EntityRequest{
		Entity: "designs",
		ID:     created.ID,
		Body:   model.UpdateDesign{Content: &newContent},
	})
	if err != nil {
		t.Fatalf("update design: %v", err)
	}
	if err := json.Unmarshal(result, &updated); err != nil {
		t.Fatalf("unmarshal updated design: %v", err)
	}
	if updated.Content != newContent {
		t.Errorf("updated content = %q, want %q", updated.Content, newContent)
	}

	// LIST
	result, err = sendStorageRequest(t, transport, "list", plugin.EntityRequest{
		Entity: "designs",
		Filter: storage.DesignFilter{ProjectID: task.ProjectID, TaskID: task.ID},
	})
	if err != nil {
		t.Fatalf("list designs: %v", err)
	}
	var listEnvelope struct {
		Data []model.Design `json:"data"`
	}
	if err := json.Unmarshal(result, &listEnvelope); err != nil {
		t.Fatalf("unmarshal list designs: %v", err)
	}
	if len(listEnvelope.Data) != 1 {
		t.Fatalf("list designs count = %d, want 1", len(listEnvelope.Data))
	}

	// DELETE
	_, err = sendStorageRequest(t, transport, "delete", plugin.EntityRequest{
		Entity: "designs",
		ID:     created.ID,
	})
	if err != nil {
		t.Fatalf("delete design: %v", err)
	}

	// Verify deleted — list should return empty.
	result, err = sendStorageRequest(t, transport, "list", plugin.EntityRequest{
		Entity: "designs",
		Filter: storage.DesignFilter{ProjectID: task.ProjectID, TaskID: task.ID},
	})
	if err != nil {
		t.Fatalf("list designs after delete: %v", err)
	}
	var listEnvelope2 struct {
		Data []model.Design `json:"data"`
	}
	if err := json.Unmarshal(result, &listEnvelope2); err != nil {
		t.Fatalf("unmarshal list designs after delete: %v", err)
	}
	if len(listEnvelope2.Data) != 0 {
		t.Errorf("list designs after delete count = %d, want 0", len(listEnvelope2.Data))
	}
}

func TestStorageHandler_Design_GetRequiresIDOrFilter(t *testing.T) {
	transport, _, _ := newTestTransport(t)

	pe := sendStorageErr(t, transport, "get", plugin.EntityRequest{
		Entity: "designs",
	})
	if pe.Code != "INVALID_PARAMS" {
		t.Errorf("expected INVALID_PARAMS, got %q", pe.Code)
	}
}

func TestStorageHandler_Design_ApprovalRequiresOwnedWriter(t *testing.T) {
	transport, store, projectID := newTestTransport(t)
	ctx := context.Background()
	tasks := service.NewTaskService(service.DepsFromFullStore(store))
	task, err := tasks.Create(ctx, model.CreateTask{ProjectID: projectID, Title: "Reviewed design", NeedsDesign: true})
	if err != nil {
		t.Fatal(err)
	}
	content := `<problem_analysis>context</problem_analysis><proposed_solution>existing solution<alternatives_considered>other</alternatives_considered></proposed_solution><implementation_plan>implement<phases>test</phases></implementation_plan><technical_decisions>reuse</technical_decisions><testing_strategy>verify</testing_strategy><risk_assessment>compatibility</risk_assessment>`
	design, err := store.CreateDesign(ctx, model.CreateDesign{TaskID: task.ID, Content: content, Author: "author"})
	if err != nil {
		t.Fatal(err)
	}
	structural, err := designgate.NewDesignReviewPipeline("local", service.NewKnowledgeService(store).SearchDesignDecisions).Run(ctx, designgate.DesignInput{Document: designgate.ParseSections(content), TaskID: task.ID, ProjectID: task.ProjectID})
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := service.NewReviewResultService(store).RecordStructuralDesignReview(ctx, design, structural)
	if err != nil {
		t.Fatal(err)
	}
	approved := "approved"
	approver := "operator"
	for _, name := range []*string{nil, &approver} {
		pe := sendStorageErr(t, transport, "update", plugin.EntityRequest{Entity: "designs", ID: design.ID, Body: model.UpdateDesign{Status: &approved, Approver: name}})
		if pe.Code != "INVALID_PARAMS" || !strings.Contains(pe.Message, "--override-reason") {
			t.Fatalf("generic storage update must refuse approval: %+v", pe)
		}
	}
	out, err := service.NewDesignAttestationService(store.(storage.DesignAttestationTransactionStore), tasks).Attest(ctx, service.DesignAttestationCommand{TaskID: task.ID, StructuralReviewID: receipt.ID, ReviewerID: "reviewer", ReviewerKind: "human", Verdict: "APPROVED"})
	if err != nil {
		t.Fatal(err)
	}
	evidence, err := designtransition.Evidence(ctx, designapproval.PortsFromStore(store), out.Design)
	if err != nil {
		t.Fatal(err)
	}
	result, err := designtransition.ReviewCleanGate(ctx, evidence)
	if err != nil || !result.Passed {
		t.Fatalf("attestation refused: %+v / %v", result, err)
	}
}

func TestStorageHandler_Design_DuplicateReturnsConflict(t *testing.T) {
	transport, store, projectID := newTestTransport(t)

	task, err := store.CreateTask(context.Background(), model.CreateTask{
		ProjectID: projectID,
		Title:     "Duplicate Design Task",
	})
	if err != nil {
		t.Fatalf("create task: %v", err)
	}

	payload := plugin.EntityRequest{
		Entity: "designs",
		Body: model.CreateDesign{
			TaskID:  task.ID,
			Content: `{"problem_analysis":"test"}`,
		},
	}
	if _, err := sendStorageRequest(t, transport, "create", payload); err != nil {
		t.Fatalf("first create design: %v", err)
	}

	pe := sendStorageErr(t, transport, "create", payload)
	if pe.Code != "CONFLICT" {
		t.Fatalf("error code = %q, want CONFLICT", pe.Code)
	}
}

func TestStorageHandler_Task_GetMissingReturnsNotFound(t *testing.T) {
	transport, _, _ := newTestTransport(t)

	pe := sendStorageErr(t, transport, "get", plugin.EntityRequest{
		Entity: "tasks",
		ID:     "missing-task",
	})
	if pe.Code != "NOT_FOUND" {
		t.Fatalf("error code = %q, want NOT_FOUND", pe.Code)
	}
}
