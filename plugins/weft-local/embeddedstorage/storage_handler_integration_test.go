package embeddedstorage

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	plugin "wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/storeinit"
	"wefthq.dev/weft/plugins/weft-local/storage"
	"wefthq.dev/weft/plugins/weft-local/storage/pluginadapter" //nolint:staticcheck // integration coverage still pins the deprecated storage IPC bridge during its teardown phase.
)

// setupIntegrationStack builds the full StorageAdapter -> ComponentRouter ->
// EmbeddedTransport -> StorageHandler -> SQLiteStore stack. All layers are
// real -- no mocks.
func setupIntegrationStack(t *testing.T) *pluginadapter.StorageAdapter {
	t.Helper()

	// 1. Real SQLiteStore with temp DB.
	store, err := sqlite.New(t.TempDir()+"/integration.db", t.TempDir(), false)
	if err != nil {
		t.Fatalf("create SQLiteStore: %v", err)
	}
	t.Cleanup(func() { store.Close() })

	// 2. EmbeddedTransport with all storage handlers registered.
	transport := NewEmbeddedTransport()
	if err := RegisterBuiltinStorage(transport, store); err != nil {
		t.Fatalf("RegisterBuiltinStorage: %v", err)
	}

	// 3. PluginManager with embedded plugin loaded via transport.
	mgr := plugin.NewPluginManager()
	manifest := &plugin.Manifest{
		Name:      "builtin-storage",
		Version:   "1.0.0",
		Transport: "stdio",  // required by validation but unused for embedded
		Binary:    "unused", // required by validation but unused for embedded
		Components: plugin.NewComponentMap(map[string]*plugin.Component{
			"storage": &plugin.Component{Enabled: true},
		}),
	}
	mgr.LoadEmbeddedWithTransport(manifest, transport)

	// 4. ComponentRouter wired to plugin manager.
	router := plugin.NewComponentRouter(mgr)

	// 5. StorageAdapter using the router.
	return pluginadapter.NewStorageAdapter(router)
}

// TestStorageHandlerIntegration_ProjectCRUD exercises:
// create project -> list projects -> verify project in list.
func TestStorageHandlerIntegration_ProjectCRUD(t *testing.T) {
	adapter := setupIntegrationStack(t)
	ctx := context.Background()

	// Create a project.
	project, err := adapter.CreateProject(ctx, model.CreateProject{
		Name:        "Integration Test Project",
		Description: "Testing full round-trip",
	})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	if project.ID == "" {
		t.Fatal("CreateProject returned empty ID")
	}
	if project.Name != "Integration Test Project" {
		t.Errorf("Name = %q, want %q", project.Name, "Integration Test Project")
	}

	// List projects and verify.
	projects, err := adapter.ListProjects(ctx, storage.ProjectFilter{})
	if err != nil {
		t.Fatalf("ListProjects: %v", err)
	}
	if len(projects) != 1 {
		t.Fatalf("ListProjects returned %d projects, want 1", len(projects))
	}
	if projects[0].ID != project.ID {
		t.Errorf("listed project ID = %q, want %q", projects[0].ID, project.ID)
	}

	// Get by ID.
	got, err := adapter.GetProject(ctx, project.ID)
	if err != nil {
		t.Fatalf("GetProject: %v", err)
	}
	if got.Name != project.Name {
		t.Errorf("GetProject Name = %q, want %q", got.Name, project.Name)
	}
}

// TestStorageHandlerIntegration_ProjectAndTask exercises:
// create project -> create task in project -> list tasks -> verify task.
func TestStorageHandlerIntegration_ProjectAndTask(t *testing.T) {
	adapter := setupIntegrationStack(t)
	ctx := context.Background()

	// Create project.
	project, err := adapter.CreateProject(ctx, model.CreateProject{
		Name: "Task Test Project",
	})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}

	// Create task in project.
	task, err := adapter.CreateTask(ctx, model.CreateTask{
		ProjectID:   project.ID,
		Title:       "Integration Test Task",
		Description: "A task for integration testing",
		Priority:    "high",
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if task.ID == "" {
		t.Fatal("CreateTask returned empty ID")
	}
	if task.ProjectID != project.ID {
		t.Errorf("task.ProjectID = %q, want %q", task.ProjectID, project.ID)
	}

	// List tasks filtered by project.
	tasks, err := adapter.ListTasks(ctx, storage.TaskFilter{ProjectID: project.ID})
	if err != nil {
		t.Fatalf("ListTasks: %v", err)
	}
	if len(tasks) != 1 {
		t.Fatalf("ListTasks returned %d tasks, want 1", len(tasks))
	}
	if tasks[0].Title != "Integration Test Task" {
		t.Errorf("task title = %q, want %q", tasks[0].Title, "Integration Test Task")
	}

	// Get task by ID.
	gotTask, err := adapter.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if gotTask.Title != task.Title {
		t.Errorf("GetTask Title = %q, want %q", gotTask.Title, task.Title)
	}
}

// TestStorageHandlerIntegration_TaskDependencies exercises:
// create dependency -> list deps -> check cycle (no cycle) -> add reverse dep -> check cycle (has cycle).
func TestStorageHandlerIntegration_TaskDependencies(t *testing.T) {
	adapter := setupIntegrationStack(t)
	ctx := context.Background()

	// Create project and two tasks.
	project, err := adapter.CreateProject(ctx, model.CreateProject{Name: "Dep Test"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}

	taskA, err := adapter.CreateTask(ctx, model.CreateTask{
		ProjectID: project.ID,
		Title:     "Task A",
	})
	if err != nil {
		t.Fatalf("CreateTask A: %v", err)
	}

	taskB, err := adapter.CreateTask(ctx, model.CreateTask{
		ProjectID: project.ID,
		Title:     "Task B",
	})
	if err != nil {
		t.Fatalf("CreateTask B: %v", err)
	}

	// Create dependency: A depends on B.
	dep, err := adapter.CreateTaskDependency(ctx, model.CreateTaskDependency{
		TaskID:          taskA.ID,
		DependsOnTaskID: taskB.ID,
	})
	if err != nil {
		t.Fatalf("CreateTaskDependency: %v", err)
	}
	if dep.ID == "" {
		t.Fatal("CreateTaskDependency returned empty ID")
	}

	// List dependencies for task A.
	deps, err := adapter.ListTaskDependencies(ctx, storage.TaskDependencyFilter{
		TaskID: taskA.ID,
	})
	if err != nil {
		t.Fatalf("ListTaskDependencies: %v", err)
	}
	if len(deps) != 1 {
		t.Fatalf("ListTaskDependencies returned %d, want 1", len(deps))
	}
	if deps[0].DependsOnTaskID != taskB.ID {
		t.Errorf("DependsOnTaskID = %q, want %q", deps[0].DependsOnTaskID, taskB.ID)
	}

	// Check cycle: B depends on A would create a cycle (A->B->A).
	hasCycle, err := adapter.HasTaskDependencyCycle(ctx, taskB.ID, taskA.ID)
	if err != nil {
		t.Fatalf("HasTaskDependencyCycle: %v", err)
	}
	if !hasCycle {
		t.Error("HasTaskDependencyCycle = false, want true (B->A would create A->B->A cycle)")
	}

	// Check non-cycle: C depends on A is fine (no reverse path).
	taskC, err := adapter.CreateTask(ctx, model.CreateTask{
		ProjectID: project.ID,
		Title:     "Task C",
	})
	if err != nil {
		t.Fatalf("CreateTask C: %v", err)
	}

	hasCycle, err = adapter.HasTaskDependencyCycle(ctx, taskC.ID, taskA.ID)
	if err != nil {
		t.Fatalf("HasTaskDependencyCycle (no cycle): %v", err)
	}
	if hasCycle {
		t.Error("HasTaskDependencyCycle = true, want false (C->A has no reverse path)")
	}
}

// TestStorageHandlerIntegration_ReviewResult exercises:
// create review result -> get by ID -> verify.
func TestStorageHandlerIntegration_ReviewResult(t *testing.T) {
	adapter := setupIntegrationStack(t)
	ctx := context.Background()

	// Create prerequisite project + task for the review result.
	project, err := adapter.CreateProject(ctx, model.CreateProject{Name: "Review Test"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	task, err := adapter.CreateTask(ctx, model.CreateTask{
		ProjectID: project.ID,
		Title:     "Reviewed Task",
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	// Create review result.
	review, err := adapter.CreateReviewResult(ctx, model.CreateReviewResult{
		TaskID:       task.ID,
		ReviewType:   model.ReviewTypeDesign,
		Verdict:      model.ReviewVerdictApproved,
		FindingsJSON: `{"summary": "looks good"}`,
	})
	if err != nil {
		t.Fatalf("CreateReviewResult: %v", err)
	}
	if review.ID == "" {
		t.Fatal("CreateReviewResult returned empty ID")
	}

	// Get review by ID.
	got, err := adapter.GetReviewResult(ctx, review.ID)
	if err != nil {
		t.Fatalf("GetReviewResult: %v", err)
	}
	if got.TaskID != task.ID {
		t.Errorf("review TaskID = %q, want %q", got.TaskID, task.ID)
	}
	if got.Verdict != model.ReviewVerdictApproved {
		t.Errorf("review Verdict = %q, want %q", got.Verdict, model.ReviewVerdictApproved)
	}
	if got.FindingsJSON != `{"summary": "looks good"}` {
		t.Errorf("review FindingsJSON = %q, want %q", got.FindingsJSON, `{"summary": "looks good"}`)
	}
}

// TestStorageHandlerIntegration_FullWorkflow exercises the complete linked hierarchy:
// project -> epic -> journey -> task -> design -> verify all linked.
func TestStorageHandlerIntegration_FullWorkflow(t *testing.T) {
	adapter := setupIntegrationStack(t)
	ctx := context.Background()

	// Create project.
	project, err := adapter.CreateProject(ctx, model.CreateProject{
		Name:        "Full Workflow Project",
		Description: "End-to-end integration test",
	})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}

	// Create epic linked to project.
	epic, err := adapter.CreateEpic(ctx, model.CreateEpic{
		ProjectID:   project.ID,
		Name:        "Core Epic",
		Description: "Main feature epic",
	})
	if err != nil {
		t.Fatalf("CreateEpic: %v", err)
	}
	if epic.ProjectID != project.ID {
		t.Errorf("epic.ProjectID = %q, want %q", epic.ProjectID, project.ID)
	}

	// Create journey linked to epic.
	journey, err := adapter.CreateJourney(ctx, model.CreateJourney{
		EpicID:      epic.ID,
		Name:        "User Signup Journey",
		Description: "New user registration flow",
	})
	if err != nil {
		t.Fatalf("CreateJourney: %v", err)
	}
	if journey.EpicID != epic.ID {
		t.Errorf("journey.EpicID = %q, want %q", journey.EpicID, epic.ID)
	}

	// Create task linked to project, epic, and journey.
	task, err := adapter.CreateTask(ctx, model.CreateTask{
		ProjectID: project.ID,
		EpicID:    epic.ID,
		JourneyID: journey.ID,
		Title:     "Implement signup form",
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if task.ProjectID != project.ID {
		t.Errorf("task.ProjectID = %q, want %q", task.ProjectID, project.ID)
	}
	if task.JourneyID != journey.ID {
		t.Errorf("task.JourneyID = %q, want %q", task.JourneyID, journey.ID)
	}

	// Create design linked to task.
	design, err := adapter.CreateDesign(ctx, model.CreateDesign{
		TaskID:  task.ID,
		Content: `{"problem_analysis": {"context": "signup form needed"}}`,
	})
	if err != nil {
		t.Fatalf("CreateDesign: %v", err)
	}
	if design.TaskID != task.ID {
		t.Errorf("design.TaskID = %q, want %q", design.TaskID, task.ID)
	}

	// Verify all entities are retrievable and linked.
	gotProject, err := adapter.GetProject(ctx, project.ID)
	if err != nil {
		t.Fatalf("GetProject: %v", err)
	}
	if gotProject.Name != "Full Workflow Project" {
		t.Errorf("project name = %q, want %q", gotProject.Name, "Full Workflow Project")
	}

	gotEpic, err := adapter.GetEpic(ctx, epic.ID)
	if err != nil {
		t.Fatalf("GetEpic: %v", err)
	}
	if gotEpic.ProjectID != project.ID {
		t.Errorf("epic.ProjectID = %q, want %q", gotEpic.ProjectID, project.ID)
	}

	gotJourney, err := adapter.GetJourney(ctx, journey.ID)
	if err != nil {
		t.Fatalf("GetJourney: %v", err)
	}
	if gotJourney.EpicID != epic.ID {
		t.Errorf("journey.EpicID = %q, want %q", gotJourney.EpicID, epic.ID)
	}

	gotTask, err := adapter.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if gotTask.ProjectID != project.ID {
		t.Errorf("task.ProjectID = %q, want %q", gotTask.ProjectID, project.ID)
	}

	gotDesign, err := adapter.GetDesign(ctx, design.ID)
	if err != nil {
		t.Fatalf("GetDesign: %v", err)
	}
	if gotDesign.TaskID != task.ID {
		t.Errorf("design.TaskID = %q, want %q", gotDesign.TaskID, task.ID)
	}

	// Verify list operations with filters.
	epics, err := adapter.ListEpics(ctx, storage.EpicFilter{ProjectID: project.ID})
	if err != nil {
		t.Fatalf("ListEpics: %v", err)
	}
	if len(epics) != 1 {
		t.Errorf("ListEpics returned %d, want 1", len(epics))
	}

	journeys, err := adapter.ListJourneys(ctx, storage.JourneyFilter{ProjectID: project.ID, EpicID: epic.ID})
	if err != nil {
		t.Fatalf("ListJourneys: %v", err)
	}
	if len(journeys) != 1 {
		t.Errorf("ListJourneys returned %d, want 1", len(journeys))
	}

	tasks, err := adapter.ListTasks(ctx, storage.TaskFilter{ProjectID: project.ID})
	if err != nil {
		t.Fatalf("ListTasks: %v", err)
	}
	if len(tasks) != 1 {
		t.Errorf("ListTasks returned %d, want 1", len(tasks))
	}

	designs, err := adapter.ListDesigns(ctx, storage.DesignFilter{ProjectID: project.ID, TaskID: task.ID})
	if err != nil {
		t.Fatalf("ListDesigns: %v", err)
	}
	if len(designs) != 1 {
		t.Errorf("ListDesigns returned %d, want 1", len(designs))
	}
}

type readPolicyIntegrationStore struct {
	storage.Store
	handle *storeinit.LazyHandle
	path   string
}

func (s *readPolicyIntegrationStore) GetRelease(ctx context.Context, id string) (*model.Release, error) {
	resolved, err := s.handle.ResolveRead(ctx, s.path, storeinit.AbsentReadPolicy{RefusalMessage: "selected store absent; canonical store elsewhere"})
	if err != nil {
		return nil, err
	}
	return resolved.GetRelease(ctx, id)
}
func TestStorageDispatcher_WritePreReadUsesWriteAccess(t *testing.T) {
	for _, method := range []string{"get", "update"} {
		t.Run(method, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "alternate.db")
			handle := storeinit.NewLazyHandle(func() (storage.Store, error) { return storeinit.OpenSQLite(path, root, false) }, nil)
			t.Cleanup(func() {
				if err := handle.Close(); err != nil {
					t.Errorf("close handle: %v", err)
				}
			})
			d := newStorageDispatcher()
			registerBuiltinHandlers(d, &readPolicyIntegrationStore{handle: handle, path: path})
			_, err := d.handlerFor(method)(context.Background(), json.RawMessage(`{"entity":"releases","id":"missing","body":{"status":"active"}}`))
			if method == "get" {
				if err == nil || !strings.Contains(err.Error(), "selected store absent") {
					t.Fatalf("pure read did not refuse: %v", err)
				}
				if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Fatalf("pure read created store: %v", err)
				}
			} else {
				if err == nil || !strings.Contains(err.Error(), "not found") {
					t.Fatalf("write preparatory read used refusal posture: %v", err)
				}
				if _, err := os.Stat(path); err != nil {
					t.Fatalf("write preparatory read did not create: %v", err)
				}
			}
		})
	}
}
