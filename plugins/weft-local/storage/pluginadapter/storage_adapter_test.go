package pluginadapter

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"testing"
	"time"

	plugincore "wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/plugins/weft-local/model"
	"wefthq.dev/weft/plugins/weft-local/storage"
)

type testTaskLifecycleUpdate struct {
	status            *model.TaskStatus
	claimedBy         *string
	claimedAt         **time.Time
	completedAt       **time.Time
	assignedTo        *string
	expectedUpdatedAt *time.Time
}

func (u testTaskLifecycleUpdate) Status() *model.TaskStatus     { return u.status }
func (u testTaskLifecycleUpdate) ClaimedBy() *string            { return u.claimedBy }
func (u testTaskLifecycleUpdate) ClaimedAt() **time.Time        { return u.claimedAt }
func (u testTaskLifecycleUpdate) CompletedAt() **time.Time      { return u.completedAt }
func (u testTaskLifecycleUpdate) AssignedTo() *string           { return u.assignedTo }
func (u testTaskLifecycleUpdate) ExpectedUpdatedAt() *time.Time { return u.expectedUpdatedAt }

// storageEchoTransport echoes back the request params as the result, allowing
// tests to verify that the StorageAdapter correctly serializes requests.
type storageEchoTransport struct {
	lastComponent string
	lastMethod    string
	lastParams    json.RawMessage
	// response overrides the echo behavior with a fixed response.
	response json.RawMessage
	// responses is an optional queue: if set, each Send pops the first entry.
	// Falls back to response when empty.
	responses []json.RawMessage
}

func (t *storageEchoTransport) Send(_ context.Context, req *plugincore.Request) (*plugincore.Response, error) {
	t.lastComponent = req.Component
	t.lastMethod = req.Method
	t.lastParams = req.Params

	var result json.RawMessage
	if len(t.responses) > 0 {
		result = t.responses[0]
		t.responses = t.responses[1:]
	} else {
		result = t.response
	}
	if result == nil {
		result = req.Params
	}
	return &plugincore.Response{
		Type:      plugincore.TypeResponse,
		Result:    result,
		RequestID: req.RequestID,
	}, nil
}

func (t *storageEchoTransport) Listen(_ context.Context) <-chan plugincore.Message {
	ch := make(chan plugincore.Message)
	close(ch)
	return ch
}

func (t *storageEchoTransport) Close() error { return nil }

// setupStorageAdapter creates a StorageAdapter backed by an echo transport.
func setupStorageAdapter() (*StorageAdapter, *storageEchoTransport) {
	transport := &storageEchoTransport{}
	pm := plugincore.NewPluginManager()
	pm.InsertTestPlugin("test-storage", &plugincore.ManagedPlugin{
		Discovered:  plugincore.DiscoveredPlugin{Manifest: &plugincore.Manifest{Name: "test-storage"}, Source: "user"},
		Transport:   transport,
		State:       plugincore.StateActive,
		ActiveComps: map[string]bool{"storage": true},
	})
	router := plugincore.NewComponentRouter(pm)
	adapter := NewStorageAdapter(router)
	return adapter, transport
}

func TestStorageAdapter_CountReleaseTasksByStatus(t *testing.T) {
	adapter, transport := setupStorageAdapter()
	transport.response = json.RawMessage(`{"items":[{"status":"todo"},{"status":"completed"},{"status":"completed"}]}`)
	counts, err := adapter.CountReleaseTasksByStatus(t.Context(), "target")
	want := map[model.TaskStatus]int{model.TaskStatusTodo: 1, model.TaskStatusCompleted: 2}
	if err != nil || !maps.Equal(counts, want) {
		t.Fatalf("counts = %v, err = %v, want %v", counts, err, want)
	}
	var request struct {
		Entity string
		Filter map[string]any
	}
	if err := json.Unmarshal(transport.lastParams, &request); err != nil {
		t.Fatal(err)
	}
	if transport.lastMethod != "list" || request.Entity != "tasks" ||
		!maps.Equal(request.Filter, map[string]any{"release_id": "target", "all_projects": true}) {
		t.Fatalf("expected unpaginated release query, got %s %s", transport.lastMethod, transport.lastParams)
	}

	transport.response = json.RawMessage(`{"items":[{"status":"completed"}],"pagination":{"has_more":true}}`)
	if _, err := adapter.CountReleaseTasksByStatus(t.Context(), "target"); !errors.Is(err, model.ErrServiceUnavailable) {
		t.Fatalf("expected a partial response error, got %v", err)
	}
}

func TestStorageAdapter_CreateReviewResult_SendsReviewResultBody(t *testing.T) {
	adapter, transport := setupStorageAdapter()
	transport.response = json.RawMessage(`{
		"id": 12345,
		"task_id": "task-1",
		"agent_name": "reviewer@example.com",
		"title": "Design review: task-1 (approved)",
		"content": "metadata",
		"review_type": "design",
		"verdict": "approved",
		"findings_json": "[]",
		"score": 100
	}`)

	result, err := adapter.CreateReviewResult(context.Background(), model.CreateReviewResult{
		TaskID:       "task-1",
		ReviewType:   model.ReviewTypeDesign,
		Verdict:      model.ReviewVerdictApproved,
		FindingsJSON: "[]",
		AgentName:    "reviewer@example.com",
		Title:        "Design review: task-1 (approved)",
		Content:      "metadata",
		Score:        100,
	})
	if err != nil {
		t.Fatalf("CreateReviewResult: %v", err)
	}
	if result.ID != "12345" {
		t.Errorf("ID = %q, want numeric cloud ID string", result.ID)
	}
	if result.Title != "Design review: task-1 (approved)" {
		t.Errorf("Title = %q, want metadata title", result.Title)
	}
	if result.Score != 100 {
		t.Errorf("Score = %v, want 100", result.Score)
	}

	var params struct {
		Body struct {
			Title   string `json:"title"`
			Content string `json:"content"`
			Tags    string `json:"tags"`
		} `json:"body"`
	}
	if err := json.Unmarshal(transport.lastParams, &params); err != nil {
		t.Fatalf("unmarshal sent params: %v", err)
	}
	if params.Body.Title != "Design review: task-1 (approved)" || params.Body.Content != "metadata" {
		t.Fatalf("sent body title/content = %q/%q, want original review result values", params.Body.Title, params.Body.Content)
	}
	if params.Body.Tags != "" {
		t.Fatalf("sent body tags = %q, want no adapter-owned metadata projection", params.Body.Tags)
	}
}

func TestStorageAdapter_ListReviewResults_DecodesReviewResults(t *testing.T) {
	adapter, transport := setupStorageAdapter()
	transport.response = json.RawMessage(`{
		"items": [
			{
				"id": 1,
				"task_id": "task-1",
				"agent_name": "reviewer@example.com",
				"title": "Design review: task-1 (approved)",
				"content": "metadata",
				"review_type": "design",
				"verdict": "approved",
				"findings_json": "[]",
				"score": 100
			},
			{
				"id": 2,
				"task_id": "task-1",
				"title": "ordinary note",
				"content": "not a review result"
			}
		]
	}`)

	results, err := adapter.ListReviewResults(context.Background(), storage.ReviewResultFilter{
		TaskID:     "task-1",
		ReviewType: model.ReviewTypeDesign,
	})
	if err != nil {
		t.Fatalf("ListReviewResults: %v", err)
	}
	if len(results) != 1 {
		t.Fatalf("results = %d, want 1 review metadata result", len(results))
	}
	if results[0].Verdict != model.ReviewVerdictApproved || results[0].Score != 100 {
		t.Fatalf("decoded review = %+v, want approved score 100", results[0])
	}
}

func TestDecodeReviewResultListWireTrustsServerRows(t *testing.T) {
	raw := json.RawMessage(`{
		"items": [
			{
				"id": 1,
				"task_id": "task-1",
				"review_type": "design",
				"verdict": "approved",
				"findings_json": "[]"
			},
			{
				"id": 2,
				"task_id": "off-filter-task",
				"review_type": "code",
				"verdict": "needs_revision",
				"findings_json": "[]"
			},
			{
				"id": 3,
				"task_id": "malformed"
			}
		]
	}`)

	results, err := decodeReviewResultListWire(raw)
	if err != nil {
		t.Fatalf("decodeReviewResultListWire: %v", err)
	}
	if len(results) != 2 {
		t.Fatalf("results len = %d, want exactly the 2 server review rows", len(results))
	}
	if results[0].TaskID != "task-1" || results[1].TaskID != "off-filter-task" {
		t.Fatalf("decoded tasks = %q, %q; want server order without client filtering", results[0].TaskID, results[1].TaskID)
	}
}

func TestStorageAdapter_ListReviewResultsSendsFilterUnchanged(t *testing.T) {
	adapter, transport := setupStorageAdapter()
	transport.response = json.RawMessage(`[]`)

	filter := storage.ReviewResultFilter{
		TaskID:     "task-1",
		ReleaseID:  "release-1",
		ReviewType: model.ReviewTypeCode,
		Limit:      1,
		Offset:     2,
	}
	if _, err := adapter.ListReviewResults(context.Background(), filter); err != nil {
		t.Fatalf("ListReviewResults: %v", err)
	}

	var params struct {
		Entity string                     `json:"entity"`
		Filter storage.ReviewResultFilter `json:"filter"`
	}
	if err := json.Unmarshal(transport.lastParams, &params); err != nil {
		t.Fatalf("unmarshal sent params: %v", err)
	}
	if params.Entity != "review_results" {
		t.Fatalf("entity = %q, want review_results", params.Entity)
	}
	if params.Filter != filter {
		t.Fatalf("sent filter = %+v, want unchanged %+v", params.Filter, filter)
	}
}

func TestStorageAdapter_GetLatestReviewResultUsesLimitOneFilter(t *testing.T) {
	adapter, transport := setupStorageAdapter()
	transport.response = json.RawMessage(`{
		"data": [
			{
				"id": "latest",
				"release_id": "release-1",
				"review_type": "code",
				"verdict": "approved",
				"findings_json": "[]"
			}
		]
	}`)

	result, err := adapter.GetLatestReviewResult(context.Background(), "release-1", model.ReviewTypeCode)
	if err != nil {
		t.Fatalf("GetLatestReviewResult: %v", err)
	}
	if result == nil {
		t.Fatal("GetLatestReviewResult returned nil")
	}
	if result.ID != "latest" {
		t.Fatalf("result.ID = %q, want latest", result.ID)
	}

	var params struct {
		Entity string                     `json:"entity"`
		Filter storage.ReviewResultFilter `json:"filter"`
	}
	if err := json.Unmarshal(transport.lastParams, &params); err != nil {
		t.Fatalf("unmarshal sent params: %v", err)
	}
	want := storage.ReviewResultFilter{
		ReleaseID:  "release-1",
		ReviewType: model.ReviewTypeCode,
		Limit:      1,
	}
	if params.Entity != "review_results" {
		t.Fatalf("entity = %q, want review_results", params.Entity)
	}
	if params.Filter != want {
		t.Fatalf("sent filter = %+v, want %+v", params.Filter, want)
	}
}

// --- TestStorageComponentRouting ---

func TestStorageComponentRouting(t *testing.T) {
	t.Run("ListProjects routes to storage/list", func(t *testing.T) {
		adapter, transport := setupStorageAdapter()
		transport.response = json.RawMessage(`[]`)

		_, err := adapter.ListProjects(context.Background(), storage.ProjectFilter{})
		if err != nil {
			t.Fatalf("ListProjects: %v", err)
		}
		if transport.lastComponent != "storage" {
			t.Errorf("component = %q, want %q", transport.lastComponent, "storage")
		}
		if transport.lastMethod != "list" {
			t.Errorf("method = %q, want %q", transport.lastMethod, "list")
		}
		// Verify entity is "projects" in params.
		var params map[string]any
		_ = json.Unmarshal(transport.lastParams, &params)
		if params["entity"] != "projects" {
			t.Errorf("entity = %v, want %q", params["entity"], "projects")
		}
	})

	t.Run("GetProject routes to storage/get", func(t *testing.T) {
		adapter, transport := setupStorageAdapter()
		transport.response = json.RawMessage(`{"id":"p1","name":"Test"}`)

		result, err := adapter.GetProject(context.Background(), "p1")
		if err != nil {
			t.Fatalf("GetProject: %v", err)
		}
		if transport.lastMethod != "get" {
			t.Errorf("method = %q, want %q", transport.lastMethod, "get")
		}
		if result.ID != "p1" {
			t.Errorf("ID = %q, want %q", result.ID, "p1")
		}
	})

	t.Run("CreateTask routes to storage/create", func(t *testing.T) {
		adapter, transport := setupStorageAdapter()
		transport.response = json.RawMessage(`{"id":"t1","title":"New Task","status":"todo"}`)

		result, err := adapter.CreateTask(context.Background(), model.CreateTask{
			ProjectID: "p1",
			Title:     "New Task",
		})
		if err != nil {
			t.Fatalf("CreateTask: %v", err)
		}
		if transport.lastMethod != "create" {
			t.Errorf("method = %q, want %q", transport.lastMethod, "create")
		}
		var params map[string]any
		_ = json.Unmarshal(transport.lastParams, &params)
		if params["entity"] != "tasks" {
			t.Errorf("entity = %v, want %q", params["entity"], "tasks")
		}
		if result.ID != "t1" {
			t.Errorf("ID = %q, want %q", result.ID, "t1")
		}
	})

	t.Run("UpdateTaskLifecycle routes to storage/update_lifecycle", func(t *testing.T) {
		adapter, transport := setupStorageAdapter()
		transport.response = json.RawMessage(`{"id":"t1","title":"Task","status":"claimed","claimed_by":"agent-1","assigned_to":"agent-1"}`)

		status := model.TaskStatusClaimed
		agent := "agent-1"
		result, err := adapter.UpdateTaskLifecycle(context.Background(), "t1", testTaskLifecycleUpdate{
			status:     &status,
			claimedBy:  &agent,
			assignedTo: &agent,
		})
		if err != nil {
			t.Fatalf("UpdateTaskLifecycle: %v", err)
		}
		if transport.lastMethod != "update_lifecycle" {
			t.Errorf("method = %q, want %q", transport.lastMethod, "update_lifecycle")
		}
		var params map[string]any
		_ = json.Unmarshal(transport.lastParams, &params)
		if params["entity"] != "tasks" {
			t.Errorf("entity = %v, want %q", params["entity"], "tasks")
		}
		if params["id"] != "t1" {
			t.Errorf("id = %v, want %q", params["id"], "t1")
		}
		if result.Status != model.TaskStatusClaimed {
			t.Errorf("status = %q, want %q", result.Status, model.TaskStatusClaimed)
		}
	})

	// Regression: ExpectedUpdatedAt was silently dropped by
	// StorageAdapter.UpdateTaskLifecycle. With the fix in place it must
	// appear in the wire body as an RFC3339Nano string — mirroring the
	// ClaimTaskLifecycle envelope shape — so the receiver's
	// handleUpdateTaskLifecycle can plumb it into the storage OCC check.
	t.Run("UpdateTaskLifecycle serializes expected_updated_at (OCC token)", func(t *testing.T) {
		adapter, transport := setupStorageAdapter()
		transport.response = json.RawMessage(`{"id":"t1","title":"Task","status":"in_progress"}`)

		expected := time.Date(2026, time.May, 28, 16, 12, 14, 123456789, time.UTC)
		status := model.TaskStatusInProgress
		_, err := adapter.UpdateTaskLifecycle(context.Background(), "t1", testTaskLifecycleUpdate{
			status:            &status,
			expectedUpdatedAt: &expected,
		})
		if err != nil {
			t.Fatalf("UpdateTaskLifecycle: %v", err)
		}

		var params struct {
			Entity string `json:"entity"`
			ID     string `json:"id"`
			Body   struct {
				Status            string `json:"status"`
				ExpectedUpdatedAt string `json:"expected_updated_at"`
			} `json:"body"`
		}
		if err := json.Unmarshal(transport.lastParams, &params); err != nil {
			t.Fatalf("unmarshal sent params: %v", err)
		}
		if params.Body.ExpectedUpdatedAt == "" {
			t.Fatalf("body.expected_updated_at not serialized — OCC token silently dropped")
		}
		// Round-trip parse: must match RFC3339Nano exactly and equal the input.
		got, perr := time.Parse(time.RFC3339Nano, params.Body.ExpectedUpdatedAt)
		if perr != nil {
			t.Fatalf("body.expected_updated_at not RFC3339Nano: %v (got %q)", perr, params.Body.ExpectedUpdatedAt)
		}
		if !got.Equal(expected) {
			t.Fatalf("body.expected_updated_at = %v, want %v", got, expected)
		}
	})

	// Nil ExpectedUpdatedAt must NOT serialize the field — preserves the
	// "no OCC check requested" contract documented on
	// storage.TaskLifecycleUpdate.ExpectedUpdatedAt.
	t.Run("UpdateTaskLifecycle omits expected_updated_at when nil", func(t *testing.T) {
		adapter, transport := setupStorageAdapter()
		transport.response = json.RawMessage(`{"id":"t1","title":"Task","status":"in_progress"}`)

		status := model.TaskStatusInProgress
		_, err := adapter.UpdateTaskLifecycle(context.Background(), "t1", testTaskLifecycleUpdate{
			status: &status,
			// expectedUpdatedAt deliberately nil
		})
		if err != nil {
			t.Fatalf("UpdateTaskLifecycle: %v", err)
		}

		var params struct {
			Body map[string]any `json:"body"`
		}
		if err := json.Unmarshal(transport.lastParams, &params); err != nil {
			t.Fatalf("unmarshal sent params: %v", err)
		}
		if _, present := params.Body["expected_updated_at"]; present {
			t.Fatalf("body.expected_updated_at present with nil OCC token; want field absent so receiver treats as no-OCC")
		}
	})

	// Regression: ExpectedUpdatedAt was silently dropped by
	// StorageAdapter.UpdateTask (the data-path sibling of
	// UpdateTaskLifecycle). model.UpdateTaskData declares the field with
	// `json:"-"`, so the bare json.Marshal path the adapter used before
	// never serialized it. The fix hand-marshals the body and splices
	// expected_updated_at in as an explicit sibling field — mirroring the
	// update_lifecycle wire shape.
	t.Run("UpdateTask serializes expected_updated_at (OCC token)", func(t *testing.T) {
		adapter, transport := setupStorageAdapter()
		transport.response = json.RawMessage(`{"id":"t1","title":"Task","status":"todo"}`)

		expected := time.Date(2026, time.May, 28, 18, 12, 14, 123456789, time.UTC)
		desc := "new description"
		_, err := adapter.UpdateTask(context.Background(), "t1", model.UpdateTaskData{
			Description:       &desc,
			ExpectedUpdatedAt: &expected,
		})
		if err != nil {
			t.Fatalf("UpdateTask: %v", err)
		}

		var params struct {
			Entity string `json:"entity"`
			ID     string `json:"id"`
			Body   struct {
				Description       string `json:"description"`
				ExpectedUpdatedAt string `json:"expected_updated_at"`
			} `json:"body"`
		}
		if err := json.Unmarshal(transport.lastParams, &params); err != nil {
			t.Fatalf("unmarshal sent params: %v", err)
		}
		if params.Body.ExpectedUpdatedAt == "" {
			t.Fatalf("body.expected_updated_at not serialized — OCC token silently dropped")
		}
		got, perr := time.Parse(time.RFC3339Nano, params.Body.ExpectedUpdatedAt)
		if perr != nil {
			t.Fatalf("body.expected_updated_at not RFC3339Nano: %v (got %q)", perr, params.Body.ExpectedUpdatedAt)
		}
		if !got.Equal(expected) {
			t.Fatalf("body.expected_updated_at = %v, want %v", got, expected)
		}
		// Sibling data fields must still survive the hand-marshal path.
		if params.Body.Description != desc {
			t.Fatalf("body.description = %q, want %q (hand-marshal lost the data field)", params.Body.Description, desc)
		}
	})

	// Nil ExpectedUpdatedAt on UpdateTask must NOT serialize the field —
	// preserves the "no OCC check requested" contract symmetric with the
	// UpdateTaskLifecycle nil-omission subtest above.
	t.Run("UpdateTask omits expected_updated_at when nil", func(t *testing.T) {
		adapter, transport := setupStorageAdapter()
		transport.response = json.RawMessage(`{"id":"t1","title":"Task","status":"todo"}`)

		desc := "new description"
		_, err := adapter.UpdateTask(context.Background(), "t1", model.UpdateTaskData{
			Description: &desc,
			// ExpectedUpdatedAt deliberately nil
		})
		if err != nil {
			t.Fatalf("UpdateTask: %v", err)
		}

		var params struct {
			Body map[string]any `json:"body"`
		}
		if err := json.Unmarshal(transport.lastParams, &params); err != nil {
			t.Fatalf("unmarshal sent params: %v", err)
		}
		if _, present := params.Body["expected_updated_at"]; present {
			t.Fatalf("body.expected_updated_at present with nil OCC token; want field absent so receiver treats as no-OCC")
		}
	})

	t.Run("UpdateRelease routes to storage/update", func(t *testing.T) {
		adapter, transport := setupStorageAdapter()
		transport.response = json.RawMessage(`{"id":"r1","name":"v1.0","status":"in_progress"}`)

		status := "in_progress"
		result, err := adapter.UpdateRelease(context.Background(), "r1", model.UpdateRelease{Status: &status})
		if err != nil {
			t.Fatalf("UpdateRelease: %v", err)
		}
		if transport.lastMethod != "update" {
			t.Errorf("method = %q, want %q", transport.lastMethod, "update")
		}
		var params map[string]any
		_ = json.Unmarshal(transport.lastParams, &params)
		if params["entity"] != "releases" {
			t.Errorf("entity = %v, want %q", params["entity"], "releases")
		}
		if params["id"] != "r1" {
			t.Errorf("id = %v, want %q", params["id"], "r1")
		}
		if result.Status != "in_progress" {
			t.Errorf("status = %q, want %q", result.Status, "in_progress")
		}
	})

	t.Run("DeleteEpic routes to storage/delete", func(t *testing.T) {
		adapter, transport := setupStorageAdapter()
		transport.response = json.RawMessage(`null`)

		err := adapter.DeleteEpic(context.Background(), "e1")
		if err != nil {
			t.Fatalf("DeleteEpic: %v", err)
		}
		if transport.lastMethod != "delete" {
			t.Errorf("method = %q, want %q", transport.lastMethod, "delete")
		}
		var params map[string]any
		_ = json.Unmarshal(transport.lastParams, &params)
		if params["entity"] != "epics" {
			t.Errorf("entity = %v, want %q", params["entity"], "epics")
		}
	})

	t.Run("BatchUpdateTasks routes to storage/batch_update", func(t *testing.T) {
		adapter, transport := setupStorageAdapter()
		transport.response = json.RawMessage(`{"affected":3}`)

		status := model.TaskStatus("done")
		affected, err := adapter.BatchUpdateTasks(context.Background(),
			model.BatchTaskFilter{ProjectID: "p1"},
			model.BatchTaskUpdate{Status: &status},
		)
		if err != nil {
			t.Fatalf("BatchUpdateTasks: %v", err)
		}
		if transport.lastMethod != "batch_update" {
			t.Errorf("method = %q, want %q", transport.lastMethod, "batch_update")
		}
		if affected != 3 {
			t.Errorf("affected = %d, want 3", affected)
		}
	})

	t.Run("HasTaskDependencyCycle routes to storage/check_cycle", func(t *testing.T) {
		adapter, transport := setupStorageAdapter()
		transport.response = json.RawMessage(`{"has_cycle":true}`)

		hasCycle, err := adapter.HasTaskDependencyCycle(context.Background(), "t1", "t2")
		if err != nil {
			t.Fatalf("HasTaskDependencyCycle: %v", err)
		}
		if transport.lastMethod != "check_cycle" {
			t.Errorf("method = %q, want %q", transport.lastMethod, "check_cycle")
		}
		if !hasCycle {
			t.Error("expected has_cycle=true")
		}
	})

	t.Run("NoStorageProvider returns error", func(t *testing.T) {
		pm := plugincore.NewPluginManager()
		router := plugincore.NewComponentRouter(pm)
		adapter := NewStorageAdapter(router)

		_, err := adapter.ListProjects(context.Background(), storage.ProjectFilter{})
		if err == nil {
			t.Fatal("expected error when no storage provider")
		}
	})
}

// --- TestStorageAllSubInterfaces ---

func TestStorageAllSubInterfaces(t *testing.T) {
	adapter, transport := setupStorageAdapter()

	// Test that each sub-interface's methods route correctly by checking
	// the entity and method fields. We use the echo transport with a fixed
	// response appropriate for each call.

	type testCase struct {
		name   string
		entity string
		method string
		call   func() error
	}

	tests := []testCase{
		// ProjectStore
		{"ListProjects", "projects", "list", func() error {
			transport.response = json.RawMessage(`[]`)
			_, err := adapter.ListProjects(context.Background(), storage.ProjectFilter{})
			return err
		}},
		{"GetProject", "projects", "get", func() error {
			transport.response = json.RawMessage(`{"id":"p1"}`)
			_, err := adapter.GetProject(context.Background(), "p1")
			return err
		}},
		{"CreateProject", "projects", "create", func() error {
			transport.response = json.RawMessage(`{"id":"p1"}`)
			_, err := adapter.CreateProject(context.Background(), model.CreateProject{Name: "P"})
			return err
		}},
		{"UpdateProject", "projects", "update", func() error {
			transport.response = json.RawMessage(`{"id":"p1"}`)
			n := "new"
			_, err := adapter.UpdateProject(context.Background(), "p1", model.UpdateProject{Name: &n})
			return err
		}},
		{"DeleteProject", "projects", "delete", func() error {
			transport.response = json.RawMessage(`null`)
			return adapter.DeleteProject(context.Background(), "p1")
		}},

		// ReleaseStore
		{"ListReleases", "releases", "list", func() error {
			transport.response = json.RawMessage(`[]`)
			_, err := adapter.ListReleases(context.Background(), storage.ReleaseFilter{})
			return err
		}},
		{"GetRelease", "releases", "get", func() error {
			transport.response = json.RawMessage(`{"id":"r1"}`)
			_, err := adapter.GetRelease(context.Background(), "r1")
			return err
		}},
		{"CreateRelease", "releases", "create", func() error {
			transport.response = json.RawMessage(`{"id":"r1"}`)
			_, err := adapter.CreateRelease(context.Background(), model.CreateRelease{Name: "R"})
			return err
		}},
		{"UpdateRelease", "releases", "update", func() error {
			transport.response = json.RawMessage(`{"id":"r1"}`)
			n := "new"
			_, err := adapter.UpdateRelease(context.Background(), "r1", model.UpdateRelease{Name: &n})
			return err
		}},
		{"DeleteRelease", "releases", "delete", func() error {
			transport.response = json.RawMessage(`null`)
			return adapter.DeleteRelease(context.Background(), "r1")
		}},

		// EpicStore
		{"ListEpics", "epics", "list", func() error {
			transport.response = json.RawMessage(`[]`)
			_, err := adapter.ListEpics(context.Background(), storage.EpicFilter{})
			return err
		}},
		{"GetEpic", "epics", "get", func() error {
			transport.response = json.RawMessage(`{"id":"e1"}`)
			_, err := adapter.GetEpic(context.Background(), "e1")
			return err
		}},
		{"CreateEpic", "epics", "create", func() error {
			transport.response = json.RawMessage(`{"id":"e1"}`)
			_, err := adapter.CreateEpic(context.Background(), model.CreateEpic{Name: "E"})
			return err
		}},
		{"UpdateEpic", "epics", "update", func() error {
			transport.response = json.RawMessage(`{"id":"e1"}`)
			n := "new"
			_, err := adapter.UpdateEpic(context.Background(), "e1", model.UpdateEpic{Name: &n})
			return err
		}},
		{"DeleteEpic", "epics", "delete", func() error {
			transport.response = json.RawMessage(`null`)
			return adapter.DeleteEpic(context.Background(), "e1")
		}},

		// JourneyStore
		{"ListJourneys", "journeys", "list", func() error {
			transport.response = json.RawMessage(`[]`)
			_, err := adapter.ListJourneys(context.Background(), storage.JourneyFilter{})
			return err
		}},
		{"GetJourney", "journeys", "get", func() error {
			transport.response = json.RawMessage(`{"id":"j1"}`)
			_, err := adapter.GetJourney(context.Background(), "j1")
			return err
		}},
		{"CreateJourney", "journeys", "create", func() error {
			transport.response = json.RawMessage(`{"id":"j1"}`)
			_, err := adapter.CreateJourney(context.Background(), model.CreateJourney{Name: "J"})
			return err
		}},
		{"UpdateJourney", "journeys", "update", func() error {
			transport.response = json.RawMessage(`{"id":"j1"}`)
			n := "new"
			_, err := adapter.UpdateJourney(context.Background(), "j1", model.UpdateJourney{Name: &n})
			return err
		}},
		{"DeleteJourney", "journeys", "delete", func() error {
			transport.response = json.RawMessage(`null`)
			return adapter.DeleteJourney(context.Background(), "j1")
		}},

		// TaskStore
		{"ListTasks", "tasks", "list", func() error {
			transport.response = json.RawMessage(`[]`)
			_, err := adapter.ListTasks(context.Background(), storage.TaskFilter{})
			return err
		}},
		{"GetTask", "tasks", "get", func() error {
			transport.response = json.RawMessage(`{"id":"t1"}`)
			_, err := adapter.GetTask(context.Background(), "t1")
			return err
		}},
		{"CreateTask", "tasks", "create", func() error {
			transport.response = json.RawMessage(`{"id":"t1"}`)
			_, err := adapter.CreateTask(context.Background(), model.CreateTask{Title: "T"})
			return err
		}},
		{"UpdateTask", "tasks", "update", func() error {
			transport.response = json.RawMessage(`{"id":"t1"}`)
			n := "new"
			_, err := adapter.UpdateTask(context.Background(), "t1", model.UpdateTaskData{Title: &n})
			return err
		}},
		{"DeleteTask", "tasks", "delete", func() error {
			transport.response = json.RawMessage(`null`)
			return adapter.DeleteTask(context.Background(), "t1")
		}},
		{"BatchUpdateTasks", "tasks", "batch_update", func() error {
			transport.response = json.RawMessage(`{"affected":0}`)
			_, err := adapter.BatchUpdateTasks(context.Background(), model.BatchTaskFilter{}, model.BatchTaskUpdate{})
			return err
		}},

		// DesignStore
		{"ListDesigns", "designs", "list", func() error {
			transport.response = json.RawMessage(`[]`)
			_, err := adapter.ListDesigns(context.Background(), storage.DesignFilter{})
			return err
		}},
		{"GetDesign", "designs", "get", func() error {
			transport.response = json.RawMessage(`{"id":"d1"}`)
			_, err := adapter.GetDesign(context.Background(), "d1")
			return err
		}},
		{"GetDesignByTaskID", "designs", "get", func() error {
			transport.response = json.RawMessage(`{"id":"d1"}`)
			_, err := adapter.GetDesignByTaskID(context.Background(), "t1")
			return err
		}},
		{"CreateDesign", "designs", "create", func() error {
			transport.response = json.RawMessage(`{"id":"d1"}`)
			_, err := adapter.CreateDesign(context.Background(), model.CreateDesign{TaskID: "t1"})
			return err
		}},
		{"UpdateDesign", "designs", "update", func() error {
			transport.response = json.RawMessage(`{"id":"d1"}`)
			c := "new"
			_, err := adapter.UpdateDesign(context.Background(), "d1", model.UpdateDesign{Content: &c})
			return err
		}},
		{"DeleteDesign", "designs", "delete", func() error {
			transport.response = json.RawMessage(`null`)
			return adapter.DeleteDesign(context.Background(), "d1")
		}},

		// TaskDependencyStore
		{"CreateTaskDependency", "task_dependencies", "create", func() error {
			transport.response = json.RawMessage(`{"id":"td1"}`)
			_, err := adapter.CreateTaskDependency(context.Background(), model.CreateTaskDependency{TaskID: "t1", DependsOnTaskID: "t2"})
			return err
		}},
		{"DeleteTaskDependency", "task_dependencies", "delete", func() error {
			transport.response = json.RawMessage(`null`)
			return adapter.DeleteTaskDependency(context.Background(), "td1")
		}},
		{"ListTaskDependencies", "task_dependencies", "list", func() error {
			transport.response = json.RawMessage(`[]`)
			_, err := adapter.ListTaskDependencies(context.Background(), storage.TaskDependencyFilter{})
			return err
		}},
		{"HasTaskDependencyCycle", "task_dependencies", "check_cycle", func() error {
			transport.response = json.RawMessage(`{"has_cycle":false}`)
			_, err := adapter.HasTaskDependencyCycle(context.Background(), "t1", "t2")
			return err
		}},

		// ReleaseDependencyStore
		{"CreateReleaseDependency", "release_dependencies", "create", func() error {
			transport.response = json.RawMessage(`{"id":"rd1"}`)
			_, err := adapter.CreateReleaseDependency(context.Background(), model.CreateReleaseDependency{ReleaseID: "r1", DependsOnReleaseID: "r2"})
			return err
		}},
		{"DeleteReleaseDependency", "release_dependencies", "delete", func() error {
			transport.response = json.RawMessage(`null`)
			return adapter.DeleteReleaseDependency(context.Background(), "rd1")
		}},
		{"ListReleaseDependencies", "release_dependencies", "list", func() error {
			transport.response = json.RawMessage(`[]`)
			_, err := adapter.ListReleaseDependencies(context.Background(), storage.ReleaseDependencyFilter{})
			return err
		}},
		{"HasReleaseDependencyCycle", "release_dependencies", "check_cycle", func() error {
			transport.response = json.RawMessage(`{"has_cycle":false}`)
			_, err := adapter.HasReleaseDependencyCycle(context.Background(), "r1", "r2")
			return err
		}},

		// ReviewResultStore
		{"CreateReviewResult", "review_results", "create", func() error {
			transport.response = json.RawMessage(`{"id":"rr1"}`)
			_, err := adapter.CreateReviewResult(context.Background(), model.CreateReviewResult{TaskID: "t1"})
			return err
		}},
		{"GetReviewResult", "review_results", "get", func() error {
			transport.response = json.RawMessage(`{"id":"rr1"}`)
			_, err := adapter.GetReviewResult(context.Background(), "rr1")
			return err
		}},
		{"ListReviewResults", "review_results", "list", func() error {
			transport.response = json.RawMessage(`[]`)
			_, err := adapter.ListReviewResults(context.Background(), storage.ReviewResultFilter{})
			return err
		}},

		// StatusLogStore
		{"CreateStatusTransition", "status_transitions", "create", func() error {
			transport.response = json.RawMessage(`{"id":"st1"}`)
			_, err := adapter.CreateStatusTransition(context.Background(), model.CreateStatusTransition{TaskID: "t1"})
			return err
		}},
		{"ListStatusTransitions", "status_transitions", "list", func() error {
			transport.response = json.RawMessage(`[]`)
			_, err := adapter.ListStatusTransitions(context.Background(), storage.StatusLogFilter{})
			return err
		}},

		// AgentStore
		{"GetOrCreateAgent", "agents", "create", func() error {
			transport.response = json.RawMessage(`{"name":"agent-1","id":"a1"}`)
			_, err := adapter.GetOrCreateAgent(context.Background(), "agent-1")
			return err
		}},
		{"UpdateAgentLastSeen", "agents", "update", func() error {
			// GetAgent (list) then update — queue two responses.
			transport.responses = []json.RawMessage{
				json.RawMessage(`[{"name":"agent-1","id":"a1"}]`),
				json.RawMessage(`null`),
			}
			return adapter.UpdateAgentLastSeen(context.Background(), "agent-1")
		}},
		{"IncrementAgentTasksCompleted", "agents", "increment_tasks_completed", func() error {
			// Dedicated action — single request, no GetAgent needed.
			transport.response = json.RawMessage(`{"status":"ok"}`)
			return adapter.IncrementAgentTasksCompleted(context.Background(), "agent-1")
		}},
		{"GetAgent", "agents", "list", func() error {
			transport.response = json.RawMessage(`[{"name":"agent-1","id":"a1"}]`)
			_, err := adapter.GetAgent(context.Background(), "agent-1")
			return err
		}},
		{"ListAgents", "agents", "list", func() error {
			transport.response = json.RawMessage(`[]`)
			_, err := adapter.ListAgents(context.Background())
			return err
		}},

		// TaskProgressStore
		{"CreateTaskProgress", "task_progress", "create", func() error {
			transport.response = json.RawMessage(`{"id":"tp1"}`)
			_, err := adapter.CreateTaskProgress(context.Background(), model.CreateTaskProgress{TaskID: "t1"})
			return err
		}},
		{"ListTaskProgress", "task_progress", "list", func() error {
			transport.response = json.RawMessage(`[]`)
			_, err := adapter.ListTaskProgress(context.Background(), storage.TaskProgressFilter{})
			return err
		}},

		// WorkLogStore
		{"CreateWorkLog", "work_logs", "create", func() error {
			transport.response = json.RawMessage(`{"id":"wl1"}`)
			_, err := adapter.CreateWorkLog(context.Background(), model.CreateWorkLog{TaskID: "t1"})
			return err
		}},
		{"ListWorkLogs", "work_logs", "list", func() error {
			transport.response = json.RawMessage(`[]`)
			_, err := adapter.ListWorkLogs(context.Background(), storage.WorkLogFilter{})
			return err
		}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.call()
			if err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
			if transport.lastComponent != "storage" {
				t.Errorf("component = %q, want %q", transport.lastComponent, "storage")
			}
			if transport.lastMethod != tc.method {
				t.Errorf("method = %q, want %q", transport.lastMethod, tc.method)
			}
			// Verify entity in params.
			var params map[string]any
			_ = json.Unmarshal(transport.lastParams, &params)
			if params["entity"] != tc.entity {
				t.Errorf("entity = %v, want %q", params["entity"], tc.entity)
			}
		})
	}
}

func TestStorageAdapter_WithTx(t *testing.T) {
	adapter, transport := setupStorageAdapter()
	transport.response = json.RawMessage(`{"id":"p1","name":"TxProject"}`)

	var called bool
	err := adapter.WithTx(context.Background(), func(s storage.Store) error {
		called = true
		// Verify the store passed to the fn is the same adapter.
		_, err := s.CreateProject(context.Background(), model.CreateProject{Name: "TxProject"})
		return err
	})
	if err != nil {
		t.Fatalf("WithTx: %v", err)
	}
	if !called {
		t.Error("WithTx callback was not called")
	}
}

func TestStorageAdapter_Close(t *testing.T) {
	adapter, _ := setupStorageAdapter()
	if err := adapter.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

func TestStorageAdapter_CompileTimeInterface(t *testing.T) {
	// Verify at compile time that StorageAdapter implements storage.Store.
	var _ storage.Store = (*StorageAdapter)(nil)
}

// TestStorageAdapter_HasStorageProvider verifies the router's HasStorageProvider method.
func TestStorageAdapter_HasStorageProvider(t *testing.T) {
	pm := plugincore.NewPluginManager()
	router := plugincore.NewComponentRouter(pm)

	if router.HasStorageProvider() {
		t.Error("expected HasStorageProvider=false with no plugins")
	}

	pm.InsertTestPlugin("storage-plugin", &plugincore.ManagedPlugin{
		Discovered:  plugincore.DiscoveredPlugin{Manifest: &plugincore.Manifest{Name: "storage-plugin"}, Source: "user"},
		Transport:   &storageEchoTransport{},
		State:       plugincore.StateActive,
		ActiveComps: map[string]bool{"storage": true},
	})

	if !router.HasStorageProvider() {
		t.Error("expected HasStorageProvider=true with active storage plugin")
	}
}

// TestStorageAdapter_ListStatusTransitions_LegacyFieldNames verifies that
// legacy status-transition field names still normalize correctly inside the
// standard {"data":[...]} list envelope.
func TestStorageAdapter_ListStatusTransitions_LegacyFieldNames(t *testing.T) {
	adapter, transport := setupStorageAdapter()

	transport.response = json.RawMessage(`{
		"data": [
			{
				"id": "st1",
				"task_id": "t1",
				"old_status": "todo",
				"new_status": "claimed",
				"changed_by": "agent-1",
				"change_reason": "claimed for work",
				"created_at": "2026-03-18T12:00:00Z"
			},
			{
				"id": "st2",
				"task_id": "t1",
				"old_status": "claimed",
				"new_status": "in_progress",
				"changed_by": "agent-1",
				"created_at": "2026-03-18T12:01:00Z"
			}
		]
	}`)

	transitions, err := adapter.ListStatusTransitions(context.Background(), storage.StatusLogFilter{TaskID: "t1"})
	if err != nil {
		t.Fatalf("ListStatusTransitions: %v", err)
	}
	if len(transitions) != 2 {
		t.Fatalf("expected 2 transitions, got %d", len(transitions))
	}

	// Verify field name normalization: old_status -> from_status, new_status -> to_status.
	if transitions[0].FromStatus != "todo" {
		t.Errorf("transitions[0].FromStatus = %q, want %q", transitions[0].FromStatus, "todo")
	}
	if transitions[0].ToStatus != "claimed" {
		t.Errorf("transitions[0].ToStatus = %q, want %q", transitions[0].ToStatus, "claimed")
	}
	if transitions[0].Reason != "claimed for work" {
		t.Errorf("transitions[0].Reason = %q, want %q", transitions[0].Reason, "claimed for work")
	}
	if transitions[1].FromStatus != "claimed" {
		t.Errorf("transitions[1].FromStatus = %q, want %q", transitions[1].FromStatus, "claimed")
	}
	if transitions[1].ToStatus != "in_progress" {
		t.Errorf("transitions[1].ToStatus = %q, want %q", transitions[1].ToStatus, "in_progress")
	}
}

// TestStorageAdapter_ListStatusTransitions_DataEnvelope verifies that the
// standard {"data": [...]} envelope format still works correctly.
func TestStorageAdapter_ListStatusTransitions_DataEnvelope(t *testing.T) {
	adapter, transport := setupStorageAdapter()

	transport.response = json.RawMessage(`{
		"data": [
			{
				"id": "st1",
				"task_id": "t1",
				"from_status": "todo",
				"to_status": "claimed",
				"changed_by": "agent-1",
				"changed_at": "2026-03-18T12:00:00Z"
			}
		]
	}`)

	transitions, err := adapter.ListStatusTransitions(context.Background(), storage.StatusLogFilter{TaskID: "t1"})
	if err != nil {
		t.Fatalf("ListStatusTransitions: %v", err)
	}
	if len(transitions) != 1 {
		t.Fatalf("expected 1 transition, got %d", len(transitions))
	}
	if transitions[0].FromStatus != "todo" {
		t.Errorf("FromStatus = %q, want %q", transitions[0].FromStatus, "todo")
	}
}

func TestStorageAdapter_ListStatusTransitions_ObjectEnvelope(t *testing.T) {
	adapter, transport := setupStorageAdapter()

	transport.response = json.RawMessage(`{
		"data": {
			"status_transitions": [
				{
					"id": "st1",
					"task_id": "t1",
					"from_status": "claimed",
					"to_status": "in_progress",
					"changed_by": "agent-1",
					"changed_at": "2026-03-18T12:00:00Z"
				}
			]
		}
	}`)

	transitions, err := adapter.ListStatusTransitions(context.Background(), storage.StatusLogFilter{TaskID: "t1"})
	if err != nil {
		t.Fatalf("ListStatusTransitions: %v", err)
	}
	if len(transitions) != 1 {
		t.Fatalf("expected 1 transition, got %d", len(transitions))
	}
	if transitions[0].ToStatus != "in_progress" {
		t.Errorf("ToStatus = %q, want %q", transitions[0].ToStatus, "in_progress")
	}
}

// TestNormalizeStatusTransitionFields_EmptyObjectReturnsEmptySlice is the
// regression guard for the empty-object normalization: an empty object ({}) must
// normalize to an empty slice, NOT a single all-zero-valued transition that a
// downstream caller would mistake for a real status-transition row.
func TestNormalizeStatusTransitionFields_EmptyObjectReturnsEmptySlice(t *testing.T) {
	for _, in := range []string{`{}`, `  { }  `} {
		got, err := normalizeStatusTransitionFields(json.RawMessage(in))
		if err != nil {
			t.Fatalf("normalizeStatusTransitionFields(%q): %v", in, err)
		}
		if len(got) != 0 {
			t.Fatalf("normalizeStatusTransitionFields(%q) = %d items, want 0 (got %#v)", in, len(got), got)
		}
	}
}

// TestNormalizeStatusTransitionFields_SingleObjectStillDecodes guards that the
// empty-object short-circuit does not regress decoding of a genuine single
// transition object (the legitimate "{...}" single-row case).
func TestNormalizeStatusTransitionFields_SingleObjectStillDecodes(t *testing.T) {
	in := `{"id":"st1","task_id":"t1","from_status":"todo","to_status":"claimed","changed_by":"agent-1"}`
	got, err := normalizeStatusTransitionFields(json.RawMessage(in))
	if err != nil {
		t.Fatalf("normalizeStatusTransitionFields: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("expected 1 transition, got %d", len(got))
	}
	if got[0].ID != "st1" || got[0].FromStatus != "todo" || got[0].ToStatus != "claimed" {
		t.Fatalf("single object not decoded: %#v", got[0])
	}
}

// TestStorageAdapter_ListStatusTransitions_BareArrayNoDoubleUnwrap verifies the
// redundant-data-unwrap removal: a bare array response (no "data" envelope)
// still decodes correctly now that ListStatusTransitions passes the raw
// response straight to normalizeStatusTransitionFields.
func TestStorageAdapter_ListStatusTransitions_BareArrayNoDoubleUnwrap(t *testing.T) {
	adapter, transport := setupStorageAdapter()
	transport.response = json.RawMessage(`[
		{"id":"st1","task_id":"t1","from_status":"todo","to_status":"claimed","changed_by":"a1","changed_at":"2026-03-18T12:00:00Z"}
	]`)

	transitions, err := adapter.ListStatusTransitions(context.Background(), storage.StatusLogFilter{TaskID: "t1"})
	if err != nil {
		t.Fatalf("ListStatusTransitions: %v", err)
	}
	if len(transitions) != 1 {
		t.Fatalf("expected 1 transition, got %d", len(transitions))
	}
	if transitions[0].FromStatus != "todo" {
		t.Errorf("FromStatus = %q, want todo", transitions[0].FromStatus)
	}
}

func TestStorageAdapter_ListProjects_ItemsEnvelope(t *testing.T) {
	adapter, transport := setupStorageAdapter()
	transport.response = json.RawMessage(`{"items":[{"id":"p1","name":"Test"}]}`)

	projects, err := adapter.ListProjects(context.Background(), storage.ProjectFilter{})
	if err != nil {
		t.Fatalf("expected items envelope to decode, got: %v", err)
	}
	if len(projects) != 1 || projects[0].ID != "p1" {
		t.Fatalf("expected 1 project with id p1, got %+v", projects)
	}
}

// TestStorageAdapter_GetTask_NormalizesClaimedBy verifies that GetTask
// populates claimed_by from assigned_to for tasks in claimed/in_progress status
// when the cloud BFF doesn't return a claimed_by field.
func TestStorageAdapter_GetTask_NormalizesClaimedBy(t *testing.T) {
	adapter, transport := setupStorageAdapter()

	// BFF returns assigned_to but no claimed_by for a claimed task.
	transport.response = json.RawMessage(`{
		"id": "t1",
		"title": "Test Task",
		"status": "claimed",
		"assigned_to": "agent-1",
		"project_id": "p1"
	}`)

	task, err := adapter.GetTask(context.Background(), "t1")
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if task.ClaimedBy != "agent-1" {
		t.Errorf("ClaimedBy = %q, want %q", task.ClaimedBy, "agent-1")
	}
}

// TestStorageAdapter_GetTask_NoNormalizationForTodo verifies that claimed_by
// is NOT populated from assigned_to for tasks in todo status.
func TestStorageAdapter_GetTask_NoNormalizationForTodo(t *testing.T) {
	adapter, transport := setupStorageAdapter()

	transport.response = json.RawMessage(`{
		"id": "t1",
		"title": "Test Task",
		"status": "todo",
		"assigned_to": "agent-1",
		"project_id": "p1"
	}`)

	task, err := adapter.GetTask(context.Background(), "t1")
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if task.ClaimedBy != "" {
		t.Errorf("ClaimedBy = %q, want empty for todo task", task.ClaimedBy)
	}
}

func TestStorageAdapterExplicitReadScope(t *testing.T) {
	for _, entity := range []string{"releases", "tasks", "epics", "journeys", "designs"} {
		for _, project := range []string{"", "selected-project"} {
			t.Run(entity+"/"+project, func(t *testing.T) {
				adapter, transport := setupStorageAdapter()
				transport.response = json.RawMessage(`{"data":[]}`)
				var err error
				switch entity {
				case "releases":
					_, err = adapter.ListReleases(t.Context(), storage.ReleaseFilter{ProjectID: project, Limit: 7})
				case "tasks":
					_, err = adapter.ListTasks(t.Context(), storage.TaskFilter{ProjectID: project, Limit: 7})
				case "epics":
					_, err = adapter.ListEpics(t.Context(), storage.EpicFilter{ProjectID: project, Limit: 7})
				case "journeys":
					_, err = adapter.ListJourneys(t.Context(), storage.JourneyFilter{ProjectID: project, Limit: 7})
				case "designs":
					_, err = adapter.ListDesigns(t.Context(), storage.DesignFilter{ProjectID: project, Limit: 7})
				}
				if err != nil {
					t.Fatal(err)
				}
				var sent struct {
					Filter struct {
						ProjectID   string `json:"project_id"`
						AllProjects bool   `json:"all_projects"`
						Limit       int
					}
				}
				if err := json.Unmarshal(transport.lastParams, &sent); err != nil {
					t.Fatal(err)
				}
				if sent.Filter.ProjectID != project || sent.Filter.AllProjects != (project == "") || sent.Filter.Limit != 7 {
					t.Fatalf("wire scope must preserve internal query intent: %s", transport.lastParams)
				}
			})
		}
	}
}
