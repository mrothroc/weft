package runtimeexecutor

import (
	"context"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func TestSDLCHydratorIntegration(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "test.db")

	store, err := sqlite.New(dbPath, dir, false)
	if err != nil {
		t.Fatalf("creating store: %v", err)
	}
	defer store.Close()
	hostStore := store

	ctx := context.Background()

	project, err := hostStore.CreateProject(ctx, model.CreateProject{
		Name:        "Hydration Test Project",
		Description: "Project for hydration integration test",
	})
	if err != nil {
		t.Fatalf("creating project: %v", err)
	}

	release, err := hostStore.CreateRelease(ctx, model.CreateRelease{
		ProjectID:   project.ID,
		Name:        "v2.0.0",
		Description: "Second release",
		Status:      "in_progress",
	})
	if err != nil {
		t.Fatalf("creating release: %v", err)
	}

	task, err := store.CreateTask(ctx, model.CreateTask{
		ProjectID:          project.ID,
		ReleaseID:          release.ID,
		Title:              "Implement hydration pipeline",
		Description:        "Build the complete hydration pipeline with all context",
		AcceptanceCriteria: "**Behavioral:**\n- go test ./internal/executor/... passes\n- All context fields are populated",
		Priority:           "high",
	})
	if err != nil {
		t.Fatalf("creating task: %v", err)
	}

	if _, err := hostStore.CreateDesign(ctx, model.CreateDesign{
		TaskID:  task.ID,
		Content: `{"problem_analysis":{"context":"test"},"proposed_solution":{"approach":"test"},"implementation_plan":{"phases":[]}}`,
	}); err != nil {
		t.Fatalf("creating design: %v", err)
	}

	dep1, err := store.CreateTask(ctx, model.CreateTask{
		ProjectID:   project.ID,
		ReleaseID:   release.ID,
		Title:       "Define quest struct",
		Description: "Define the Quest struct",
		Priority:    "high",
	})
	if err != nil {
		t.Fatalf("creating dep1: %v", err)
	}

	dep2, err := store.CreateTask(ctx, model.CreateTask{
		ProjectID:   project.ID,
		ReleaseID:   release.ID,
		Title:       "Define protocol types",
		Description: "Define executor protocol message types",
		Priority:    "medium",
	})
	if err != nil {
		t.Fatalf("creating dep2: %v", err)
	}

	if _, err := store.CreateTaskDependency(ctx, model.CreateTaskDependency{
		TaskID:          task.ID,
		DependsOnTaskID: dep1.ID,
	}); err != nil {
		t.Fatalf("creating dep1 link: %v", err)
	}
	if _, err := store.CreateTaskDependency(ctx, model.CreateTaskDependency{
		TaskID:          task.ID,
		DependsOnTaskID: dep2.ID,
	}); err != nil {
		t.Fatalf("creating dep2 link: %v", err)
	}

	quest, err := NewHydrator(hostStore).Hydrate(ctx, map[string]any{"task_id": task.ID})
	if err != nil {
		t.Fatalf("Hydrate: %v", err)
	}

	if quest.Task.ID != task.ID || quest.Task.Title != "Implement hydration pipeline" {
		t.Fatalf("task = %+v", quest.Task)
	}
	projectCtx := quest.Context.Extra[WeftLocalProjectKey].(ProjectContext)
	if projectCtx.Name != "Hydration Test Project" {
		t.Fatalf("project = %+v", projectCtx)
	}
	releaseCtx := quest.Context.Extra[WeftLocalReleaseKey].(ReleaseContext)
	if releaseCtx.Name != "v2.0.0" || releaseCtx.Status != "in_progress" {
		t.Fatalf("release = %+v", releaseCtx)
	}
	designCtx := quest.Context.Extra[WeftLocalDesignKey].(DesignContext)
	if designCtx.Content == "" {
		t.Fatal("design content is empty")
	}
	deps := quest.Context.Extra[WeftLocalDependenciesKey].(Dependencies)
	if len(deps) != 2 {
		t.Fatalf("dependencies count = %d, want 2", len(deps))
	}
	titles := map[string]bool{}
	for _, dep := range deps {
		titles[dep.Title] = true
	}
	if !titles["Define quest struct"] || !titles["Define protocol types"] {
		t.Fatalf("dependencies = %+v", deps)
	}
	if got := quest.Context.Extra[WeftComplexitySignalKey]; got != 2 {
		t.Fatalf("complexity signal = %v, want 2", got)
	}
	if quest.AgentGuide != AgentGuide {
		t.Fatal("AgentGuide was not populated")
	}
}
