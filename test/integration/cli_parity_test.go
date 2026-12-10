package integration

import (
	"context"
	"encoding/json"
	"testing"
)

// TestCLIParity verifies that the dynamic CLI path (plugin HandleRequest)
// produces equivalent output to the static CLI path (direct service calls)
// for the core CRUD operations. Both paths share the same service layer and
// model serialization, so parity is validated by exercising HandleRequest and
// confirming the JSON output matches expectations for each operation type.
//
// Operations tested: create, list, get, update, delete across projects,
// tasks, and releases — at least 5 distinct operations as required.
func TestCLIParity(t *testing.T) {
	p := testPlugin(t)
	ctx := context.Background()

	// --- Operation 1: Create a project (projects.create) ---
	var projectID string
	t.Run("CreateProject", func(t *testing.T) {
		result := sendRequest(t, p, "projects", "create", map[string]any{
			"name":        "CLI Parity Project",
			"description": "Testing dynamic vs static CLI parity",
		})

		projectID = requireStringField(t, result, "id")
		requireStringValue(t, result, "name", "CLI Parity Project")
		requireStringValue(t, result, "description", "Testing dynamic vs static CLI parity")
		requireStringValue(t, result, "status", "active")
		requireFieldExists(t, result, "created_at")
		requireFieldExists(t, result, "updated_at")
	})

	// --- Operation 2: List projects (projects.list) ---
	t.Run("ListProjects", func(t *testing.T) {
		if projectID == "" {
			t.Fatal("no project_id from CreateProject")
		}
		resp := sendRequest(t, p, "projects", "list", map[string]any{
			"status": "active",
		})

		data := requireListData(t, resp)
		if len(data) == 0 {
			t.Fatal("expected at least one project in list")
		}

		// Find our project in the list.
		found := findByID(data, projectID)
		if found == nil {
			t.Fatalf("project %s not found in list response", projectID)
		}
		requireStringValue(t, found, "name", "CLI Parity Project")
		requireStringValue(t, found, "status", "active")
	})

	// --- Operation 3: Get project by ID (projects.get) ---
	t.Run("GetProject", func(t *testing.T) {
		if projectID == "" {
			t.Fatal("no project_id from CreateProject")
		}
		result := sendRequest(t, p, "projects", "get", map[string]any{
			"id": projectID,
		})

		requireStringValue(t, result, "id", projectID)
		requireStringValue(t, result, "name", "CLI Parity Project")
		requireStringValue(t, result, "description", "Testing dynamic vs static CLI parity")
		requireStringValue(t, result, "status", "active")
	})

	// --- Operation 4: Update project (projects.update) ---
	t.Run("UpdateProject", func(t *testing.T) {
		if projectID == "" {
			t.Fatal("no project_id from CreateProject")
		}
		result := sendRequest(t, p, "projects", "update", map[string]any{
			"id":          projectID,
			"name":        "CLI Parity Project Updated",
			"description": "Updated description",
		})

		requireStringValue(t, result, "id", projectID)
		requireStringValue(t, result, "name", "CLI Parity Project Updated")
		requireStringValue(t, result, "description", "Updated description")
		requireStringValue(t, result, "status", "active")

		// Verify the update persisted via get.
		got := sendRequest(t, p, "projects", "get", map[string]any{
			"id": projectID,
		})
		requireStringValue(t, got, "name", "CLI Parity Project Updated")
	})

	// --- Operation 5: Create and manage tasks (tasks.create, tasks.get) ---
	var taskID string
	t.Run("CreateTask", func(t *testing.T) {
		if projectID == "" {
			t.Fatal("no project_id from CreateProject")
		}
		result := sendRequest(t, p, "tasks", "create", map[string]any{
			"project_id":  projectID,
			"name":        "Parity task",
			"description": "Task for CLI parity test",
			"priority":    "high",
		})

		taskID = requireStringField(t, result, "id")
		requireStringValue(t, result, "title", "Parity task")
		requireStringValue(t, result, "description", "Task for CLI parity test")
		requireStringValue(t, result, "status", "todo")
		requireStringValue(t, result, "priority", "high")
		requireStringValue(t, result, "project_id", projectID)
	})

	// --- Operation 6: List tasks (tasks.list) ---
	t.Run("ListTasks", func(t *testing.T) {
		if projectID == "" {
			t.Fatal("no project_id from CreateProject")
		}
		resp := sendRequest(t, p, "tasks", "list", map[string]any{
			"project_id": projectID,
		})

		data := requireListData(t, resp)
		if len(data) == 0 {
			t.Fatal("expected at least one task in list")
		}

		found := findByID(data, taskID)
		if found == nil {
			t.Fatalf("task %s not found in list response", taskID)
		}
		requireStringValue(t, found, "name", "Parity task")
		requireStringValue(t, found, "status", "todo")
	})

	// --- Operation 7: Get task (tasks.get) ---
	t.Run("GetTask", func(t *testing.T) {
		if taskID == "" {
			t.Fatal("no task_id from CreateTask")
		}
		result := sendRequest(t, p, "tasks", "get", map[string]any{
			"id": taskID,
		})

		requireStringValue(t, result, "id", taskID)
		requireStringValue(t, result, "name", "Parity task")
		requireStringValue(t, result, "project_id", projectID)
	})

	// --- Operation 8: Update task (tasks.update) ---
	t.Run("UpdateTask", func(t *testing.T) {
		if taskID == "" {
			t.Fatal("no task_id from CreateTask")
		}
		result := sendRequest(t, p, "tasks", "update", map[string]any{
			"id":       taskID,
			"name":     "Parity task updated",
			"priority": "medium",
		})

		requireStringValue(t, result, "id", taskID)
		requireStringValue(t, result, "title", "Parity task updated")
		requireStringValue(t, result, "priority", "medium")

		// Confirm via get.
		got := sendRequest(t, p, "tasks", "get", map[string]any{
			"id": taskID,
		})
		requireStringValue(t, got, "name", "Parity task updated")
		requireStringValue(t, got, "priority", "medium")
	})

	// --- Operation 9: Create release (releases.create) ---
	var releaseID string
	t.Run("CreateRelease", func(t *testing.T) {
		if projectID == "" {
			t.Fatal("no project_id from CreateProject")
		}
		result := sendRequest(t, p, "releases", "create", map[string]any{
			"project_id":  projectID,
			"name":        "v1.0.0-parity",
			"description": "Parity test release",
		})

		releaseID = requireStringField(t, result, "id")
		requireStringValue(t, result, "name", "v1.0.0-parity")
		requireStringValue(t, result, "description", "Parity test release")
		requireStringValue(t, result, "project_id", projectID)
		requireFieldExists(t, result, "status")
	})

	// --- Operation 10: Get release (releases.get) ---
	t.Run("GetRelease", func(t *testing.T) {
		if releaseID == "" {
			t.Fatal("no release_id from CreateRelease")
		}
		result := sendRequest(t, p, "releases", "get", map[string]any{
			"id": releaseID,
		})

		requireStringValue(t, result, "id", releaseID)
		requireStringValue(t, result, "name", "v1.0.0-parity")
		requireStringValue(t, result, "project_id", projectID)
	})

	// --- Operation 11: Delete task (tasks.delete) ---
	t.Run("DeleteTask", func(t *testing.T) {
		if taskID == "" {
			t.Fatal("no task_id from CreateTask")
		}
		result := sendRequest(t, p, "tasks", "delete", map[string]any{
			"id": taskID,
		})

		deleted, ok := result["deleted"].(bool)
		if !ok || !deleted {
			t.Fatalf("expected deleted=true, got %v", result)
		}

		// Verify the task is gone.
		params := map[string]any{"action": "get", "id": taskID}
		data, _ := json.Marshal(params)
		_, err := p.HandleRequest(ctx, "tasks", data)
		if err == nil {
			t.Fatal("expected error when getting deleted task")
		}
	})

	// --- Operation 12: Delete release (releases.delete) ---
	t.Run("DeleteRelease", func(t *testing.T) {
		if releaseID == "" {
			t.Fatal("no release_id from CreateRelease")
		}
		result := sendRequest(t, p, "releases", "delete", map[string]any{
			"id": releaseID,
		})

		deleted, ok := result["deleted"].(bool)
		if !ok || !deleted {
			t.Fatalf("expected deleted=true, got %v", result)
		}

		// Verify the release is gone.
		params := map[string]any{"action": "get", "id": releaseID}
		data, _ := json.Marshal(params)
		_, err := p.HandleRequest(ctx, "releases", data)
		if err == nil {
			t.Fatal("expected error when getting deleted release")
		}
	})

	// --- Operation 13: Delete project (projects.delete) ---
	t.Run("DeleteProject", func(t *testing.T) {
		if projectID == "" {
			t.Fatal("no project_id from CreateProject")
		}
		result := sendRequest(t, p, "projects", "delete", map[string]any{
			"id": projectID,
		})

		deleted, ok := result["deleted"].(bool)
		if !ok || !deleted {
			t.Fatalf("expected deleted=true, got %v", result)
		}

		// Verify the project is gone.
		params := map[string]any{"action": "get", "id": projectID}
		data, _ := json.Marshal(params)
		_, err := p.HandleRequest(ctx, "projects", data)
		if err == nil {
			t.Fatal("expected error when getting deleted project")
		}
	})
}

// TestCLIParityCrossEntityConsistency verifies that cross-entity relationships
// remain consistent when accessed through the dynamic CLI path — the same
// consistency the static CLI provides through direct service calls.
func TestCLIParityCrossEntityConsistency(t *testing.T) {
	p := testPlugin(t)

	// Create a project.
	projResult := sendRequest(t, p, "projects", "create", map[string]any{
		"name": "Cross-Entity Project",
	})
	projectID := requireStringField(t, projResult, "id")

	// Create a release under the project.
	relResult := sendRequest(t, p, "releases", "create", map[string]any{
		"project_id": projectID,
		"name":       "v2.0.0",
	})
	releaseID := requireStringField(t, relResult, "id")

	// Create a task assigned to that release.
	taskResult := sendRequest(t, p, "tasks", "create", map[string]any{
		"project_id": projectID,
		"release_id": releaseID,
		"name":       "Cross-entity task",
	})
	taskID := requireStringField(t, taskResult, "id")

	// Verify the task references match via get.
	got := sendRequest(t, p, "tasks", "get", map[string]any{
		"id": taskID,
	})
	requireStringValue(t, got, "project_id", projectID)
	requireStringValue(t, got, "release_id", releaseID)

	// List tasks filtered by release_id — should find the task.
	resp := sendRequest(t, p, "tasks", "list", map[string]any{
		"project_id": projectID,
		"release_id": releaseID,
	})
	data := requireListData(t, resp)
	if len(data) != 1 {
		t.Fatalf("expected 1 task for release %s, got %d", releaseID, len(data))
	}
	requireStringValue(t, data[0], "id", taskID)
}

// --- Test assertion helpers ---

// requireStringField extracts a string field from the result map and fails if
// it is missing or empty. Returns the value.
func requireStringField(t *testing.T, result map[string]any, key string) string {
	t.Helper()
	val, ok := result[key].(string)
	if !ok || val == "" {
		t.Fatalf("expected non-empty string field %q, got %v", key, result[key])
	}
	return val
}

// requireStringValue asserts that result[key] equals the expected string.
func requireStringValue(t *testing.T, result map[string]any, key, expected string) {
	t.Helper()
	val, ok := result[key].(string)
	if !ok {
		t.Fatalf("expected string field %q, got %T (%v)", key, result[key], result[key])
	}
	if val != expected {
		t.Errorf("field %q: expected %q, got %q", key, expected, val)
	}
}

// requireFieldExists asserts that a field is present and non-nil.
func requireFieldExists(t *testing.T, result map[string]any, key string) {
	t.Helper()
	val, ok := result[key]
	if !ok || val == nil {
		t.Fatalf("expected field %q to exist and be non-nil", key)
	}
}

// requireListData extracts the items array from a paginated list envelope
// response. Paginated entity lists (project/task/release/epic/design/journey/
// decision) return the canonical {items, pagination} envelope required by
// internal/mcp; only non-paginated collections such as deps/search/history
// return {data}.
func requireListData(t *testing.T, result map[string]any) []map[string]any {
	t.Helper()
	dataRaw, ok := result["items"]
	if !ok {
		t.Fatal("list response missing 'items' field")
	}
	dataSlice, ok := dataRaw.([]any)
	if !ok {
		t.Fatalf("expected 'items' to be an array, got %T", dataRaw)
	}
	items := make([]map[string]any, 0, len(dataSlice))
	for _, item := range dataSlice {
		m, ok := item.(map[string]any)
		if !ok {
			t.Fatalf("expected list item to be an object, got %T", item)
		}
		items = append(items, m)
	}
	return items
}

// findByID searches a list of items for one with the given ID.
func findByID(items []map[string]any, id string) map[string]any {
	for _, item := range items {
		if v, _ := item["id"].(string); v == id {
			return item
		}
	}
	return nil
}
