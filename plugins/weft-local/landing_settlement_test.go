package weftlocal

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	wire "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func landSettlementTask(t *testing.T, store *sqlite.SQLiteStore, projectID, releaseID, title string) *model.Task {
	t.Helper()
	task, err := store.CreateTask(t.Context(), model.CreateTask{
		ProjectID: projectID, ReleaseID: releaseID, Title: title, Priority: "medium",
	})
	if err != nil {
		t.Fatal(err)
	}
	return task
}

func landSettlementRequest(taskID, commit, tree string) wire.LandSettlementRequest {
	return wire.LandSettlementRequest{
		Scope:   wire.GitLandScope{Project: "/project", Repository: "/repo", TargetRef: "refs/heads/main"},
		ItemKey: "item", OperationID: "operation",
		Source:           wire.GitLandSource{Repository: "/repo", Ref: "refs/heads/result", BaseOID: strings.Repeat("1", 40), HeadOID: strings.Repeat("2", 40)},
		AppliedCommitOID: commit, VerifiedTreeOID: tree,
		OwnerInput: json.RawMessage(`{"task_id":"` + taskID + `"}`),
	}
}

func landSettlementWorkLog(t *testing.T, p *Plugin, taskID string) []model.WorkLog {
	t.Helper()
	logs, err := p.services.entity.Tasks.ListWorkLogs(t.Context(), storage.WorkLogFilter{TaskID: taskID})
	if err != nil {
		t.Fatal(err)
	}
	return logs
}

func TestSettleLandingCompletesNamedTaskWithEvidence(t *testing.T) {
	store := b4HandlerStore(t)
	p := b4HandlerPlugin(t, store)
	project, err := store.CreateProject(t.Context(), model.CreateProject{Name: "landing"})
	if err != nil {
		t.Fatal(err)
	}
	task := landSettlementTask(t, store, project.ID, "", "land me")

	commit, tree := strings.Repeat("a", 40), strings.Repeat("b", 40)
	response, err := p.SettleLanding(context.Background(), landSettlementRequest(task.ID, commit, tree), "operator")
	if err != nil {
		t.Fatal(err)
	}
	if response.Disposition != "applied" || response.Task != task.ID {
		t.Fatalf("settlement = %+v", response)
	}
	after, err := p.services.entity.Tasks.Get(t.Context(), task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Status != model.TaskStatusCompleted {
		t.Fatalf("task not completed: %+v", after)
	}
	summary := ""
	for _, row := range landSettlementWorkLog(t, p, task.ID) {
		if row.EventType == "complete" {
			summary = row.Summary
		}
	}
	if !strings.Contains(summary, commit) || !strings.Contains(summary, tree) {
		t.Fatalf("completion summary lacks the land evidence: %q", summary)
	}
}

func TestSettleLandingFlagsUnfinishedDependency(t *testing.T) {
	store := b4HandlerStore(t)
	p := b4HandlerPlugin(t, store)
	project, err := store.CreateProject(t.Context(), model.CreateProject{Name: "landing"})
	if err != nil {
		t.Fatal(err)
	}
	release, err := store.CreateRelease(t.Context(), model.CreateRelease{ProjectID: project.ID, Name: "landing", Status: "in_progress"})
	if err != nil {
		t.Fatal(err)
	}
	dependent := landSettlementTask(t, store, project.ID, release.ID, "dependent")
	if _, err := p.services.entity.Tasks.Claim(t.Context(), dependent.ID, "operator"); err != nil {
		t.Fatal(err)
	}
	enterPluginCheckedWork(t, p, dependent.ID)
	blocker := landSettlementTask(t, store, project.ID, release.ID, "blocker")
	if _, err := p.services.entity.TaskDeps.AddDependency(t.Context(), model.CreateTaskDependency{TaskID: dependent.ID, DependsOnTaskID: blocker.ID}); err != nil {
		t.Fatal(err)
	}

	commit, tree := strings.Repeat("c", 40), strings.Repeat("d", 40)
	response, err := p.SettleLanding(context.Background(), landSettlementRequest(dependent.ID, commit, tree), "operator")
	if err != nil {
		t.Fatal(err)
	}
	if response.Disposition != "flagged" || response.Reason != "completion-refused" || response.Task != dependent.ID {
		t.Fatalf("refused settlement = %+v", response)
	}
	after, err := p.services.entity.Tasks.Get(t.Context(), dependent.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Status == model.TaskStatusCompleted {
		t.Fatal("a refused completion must not complete the task")
	}
	notes := ""
	for _, row := range landSettlementWorkLog(t, p, dependent.ID) {
		if row.EventType == "progress" {
			notes = row.Summary
		}
	}
	if !strings.Contains(notes, "landing completion refused") || !strings.Contains(notes, commit) {
		t.Fatalf("refusal progress entry lacks the reason and merge commit: %q", notes)
	}
}

func TestSettleLandingUnnamedResultSkips(t *testing.T) {
	store := b4HandlerStore(t)
	p := b4HandlerPlugin(t, store)
	project, err := store.CreateProject(t.Context(), model.CreateProject{Name: "landing"})
	if err != nil {
		t.Fatal(err)
	}
	release, err := store.CreateRelease(t.Context(), model.CreateRelease{ProjectID: project.ID, Name: "landing", Status: "in_progress"})
	if err != nil {
		t.Fatal(err)
	}
	task := landSettlementTask(t, store, project.ID, release.ID, "untouched")
	if _, err := p.services.entity.Tasks.Claim(t.Context(), task.ID, "operator"); err != nil {
		t.Fatal(err)
	}
	enterPluginCheckedWork(t, p, task.ID)

	request := landSettlementRequest("", strings.Repeat("e", 40), strings.Repeat("f", 40))
	request.OwnerInput = nil
	response, err := p.SettleLanding(context.Background(), request, "operator")
	if err != nil {
		t.Fatal(err)
	}
	if response.Disposition != "skipped" || response.Reason != "no-task-named" || response.Task != "" {
		t.Fatalf("unnamed settlement = %+v", response)
	}
	after, err := p.services.entity.Tasks.Get(t.Context(), task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Status == model.TaskStatusCompleted {
		t.Fatal("an unnamed result must not complete a task")
	}
}

// A needs_design task waits at ready_for_implementation after its design is
// approved; landing its result must complete it, not flag it.
func TestLandSettlementCompletesReadyForImplementationTask(t *testing.T) {
	store := b4HandlerStore(t)
	p := b4HandlerPlugin(t, store)
	project, err := store.CreateProject(t.Context(), model.CreateProject{Name: "landing"})
	if err != nil {
		t.Fatal(err)
	}
	task := landSettlementTask(t, store, project.ID, "", "designed work")
	if _, err := p.services.entity.Tasks.TransitionTask(t.Context(), task.ID, service.TaskTransitionCommand{Status: model.TaskStatusReadyForImplementation, Force: true}); err != nil {
		t.Fatal(err)
	}

	commit, tree := strings.Repeat("c", 40), strings.Repeat("d", 40)
	response, err := p.SettleLanding(context.Background(), landSettlementRequest(task.ID, commit, tree), "operator")
	if err != nil {
		t.Fatal(err)
	}
	if response.Disposition != "applied" || response.Task != task.ID {
		t.Fatalf("settlement = %+v", response)
	}
	after, err := p.services.entity.Tasks.Get(t.Context(), task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Status != model.TaskStatusCompleted {
		t.Fatalf("ready_for_implementation task not completed: %+v", after)
	}
}
