package sqlite

import (
	"context"
	"testing"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

func TestCostAggregator(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	agg := NewCostAggregator(store.DB())

	now := time.Now().UTC()
	projectA, err := store.CreateProject(ctx, model.CreateProject{Name: "Cost Project A"})
	if err != nil {
		t.Fatalf("CreateProject A: %v", err)
	}
	projectB, err := store.CreateProject(ctx, model.CreateProject{Name: "Cost Project B"})
	if err != nil {
		t.Fatalf("CreateProject B: %v", err)
	}
	release, err := store.CreateRelease(ctx, model.CreateRelease{
		ProjectID: projectA.ID,
		Name:      "Cost Release",
		Status:    "in_progress",
	})
	if err != nil {
		t.Fatalf("CreateRelease: %v", err)
	}
	taskA, err := store.CreateTask(ctx, model.CreateTask{
		ProjectID: projectA.ID,
		ReleaseID: release.ID,
		Title:     "Cost task A",
	})
	if err != nil {
		t.Fatalf("CreateTask A: %v", err)
	}
	taskB, err := store.CreateTask(ctx, model.CreateTask{
		ProjectID: projectB.ID,
		Title:     "Cost task B",
	})
	if err != nil {
		t.Fatalf("CreateTask B: %v", err)
	}

	insertCostRecord(t, store, "cost-a", taskA.ID, "claude", 100, 20, 1.25, now.Add(-30*time.Minute))
	insertCostRecord(t, store, "cost-b", taskB.ID, "codex", 50, 10, 0.75, now.Add(-20*time.Minute))

	executors, err := agg.AggregateByExecutor(ctx, now.Add(-1*time.Hour))
	if err != nil {
		t.Fatalf("AggregateByExecutor: %v", err)
	}
	if len(executors) != 2 {
		t.Fatalf("executor summaries len = %d, want 2", len(executors))
	}
	if executors[0].ExecutorName != "claude" || executors[0].TotalAmount != 1.25 {
		t.Fatalf("top executor = %+v, want claude total 1.25", executors[0])
	}

	total, err := agg.AggregateTotal(ctx, now.Add(-1*time.Hour))
	if err != nil {
		t.Fatalf("AggregateTotal: %v", err)
	}
	if total.SessionCount != 2 || total.TotalAmount != 2.0 {
		t.Fatalf("total = %+v, want 2 sessions / 2.0", total)
	}

	releases, err := agg.AggregateByGroup(ctx, "release", "", now.Add(-1*time.Hour))
	if err != nil {
		t.Fatalf("AggregateByGroup release: %v", err)
	}
	if len(releases) != 2 {
		t.Fatalf("release summaries len = %d, want 2", len(releases))
	}
	if releases[0].GroupID != release.ID || releases[0].GroupLabel != release.Name {
		t.Fatalf("release summary = %+v, want %s/%s", releases[0], release.ID, release.Name)
	}

	projects, err := agg.AggregateByGroup(ctx, "project", projectB.ID, now.Add(-1*time.Hour))
	if err != nil {
		t.Fatalf("AggregateByGroup project filter: %v", err)
	}
	if len(projects) != 1 {
		t.Fatalf("project summaries len = %d, want 1", len(projects))
	}
	if projects[0].GroupID != projectB.ID || projects[0].GroupLabel != projectB.Name {
		t.Fatalf("project summary = %+v, want %s/%s", projects[0], projectB.ID, projectB.Name)
	}
}

func TestCostAggregatorByGroupSince(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	agg := NewCostAggregator(store.DB())

	now := time.Now().UTC()
	project, err := store.CreateProject(ctx, model.CreateProject{Name: "Cost Since Project"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	release, err := store.CreateRelease(ctx, model.CreateRelease{
		ProjectID: project.ID,
		Name:      "Cost Since Release",
		Status:    "in_progress",
	})
	if err != nil {
		t.Fatalf("CreateRelease: %v", err)
	}
	taskInside, err := store.CreateTask(ctx, model.CreateTask{
		ProjectID: project.ID,
		ReleaseID: release.ID,
		Title:     "In-window cost task",
	})
	if err != nil {
		t.Fatalf("CreateTask inside: %v", err)
	}
	taskOutside, err := store.CreateTask(ctx, model.CreateTask{
		ProjectID: project.ID,
		ReleaseID: release.ID,
		Title:     "Outside-window cost task",
	})
	if err != nil {
		t.Fatalf("CreateTask outside: %v", err)
	}

	insertCostRecord(t, store, "cost-since-inside", taskInside.ID, "claude", 100, 20, 1.25, now.Add(-10*time.Minute))
	insertCostRecord(t, store, "cost-since-outside", taskOutside.ID, "claude", 400, 80, 9.75, now.Add(-2*time.Hour))

	since := now.Add(-1 * time.Hour)
	releases, err := agg.AggregateByGroup(ctx, "release", "", since)
	if err != nil {
		t.Fatalf("AggregateByGroup release: %v", err)
	}
	if len(releases) != 1 {
		t.Fatalf("release summaries len = %d, want 1", len(releases))
	}
	if releases[0].SessionCount != 1 || releases[0].TotalAmount != 1.25 {
		t.Fatalf("release summary = %+v, want 1 session / 1.25", releases[0])
	}

	projects, err := agg.AggregateByGroup(ctx, "project", project.ID, since)
	if err != nil {
		t.Fatalf("AggregateByGroup project: %v", err)
	}
	if len(projects) != 1 {
		t.Fatalf("project summaries len = %d, want 1", len(projects))
	}
	if projects[0].SessionCount != 1 || projects[0].TotalAmount != 1.25 {
		t.Fatalf("project summary = %+v, want 1 session / 1.25", projects[0])
	}
}

func insertCostRecord(t *testing.T, store *SQLiteStore, id, taskID, executorName string, input, output int64, amount float64, completedAt time.Time) {
	t.Helper()
	startedAt := completedAt.Add(-time.Minute)
	if _, err := store.DB().ExecContext(context.Background(), `
		INSERT INTO cost_records (id, task_id, executor_name, model, input_tokens, output_tokens, duration_ms, cost_usd, started_at, completed_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id,
		taskID,
		executorName,
		"test-model",
		input,
		output,
		int64(time.Minute/time.Millisecond),
		amount,
		startedAt.Format(time.RFC3339),
		completedAt.Format(time.RFC3339),
	); err != nil {
		t.Fatalf("insert cost record: %v", err)
	}
}
