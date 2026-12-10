package weftlocal

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/daemonproto/conformancetest"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/storeinit"
	"wefthq.dev/weft/plugins/weft-local/internal/taskaudit"
)

// adhocCompletionFixture drives the real signed ad hoc effect path against a
// plugin store. The plugin handler over the same store is built by the caller,
// so the fixture never closes the store itself: b4HandlerPlugin owns that.
type adhocCompletionFixture struct {
	issuer *conformancetest.AdhocIssuer
	coord  *service.AdhocTaskCoordinator
	store  storage.Store
	scope  daemonproto.AdhocEffectScope
	taskID string
}

func newAdhocCompletionFixture(t *testing.T) *adhocCompletionFixture {
	t.Helper()
	root := t.TempDir()
	store, err := storeinit.OpenSQLite(filepath.Join(root, "sdlc.db"), root, false)
	if err != nil {
		t.Fatal(err)
	}
	project, err := store.CreateProject(t.Context(), model.CreateProject{Name: "completion fixture"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := store.CreateTask(t.Context(), model.CreateTask{ProjectID: project.ID, Title: "completion fixture"})
	if err != nil {
		t.Fatal(err)
	}
	id, err := sqlite.AdhocStoreID(t.Context(), store)
	if err != nil {
		t.Fatal(err)
	}
	attachment := daemonproto.AdhocAttachmentScope{Audience: "provider", ProviderNamespace: "namespace", StoreID: id, ProviderPartition: "partition", SourceRoot: root}
	i := conformancetest.NewAdhocIssuer(t)
	var scope daemonproto.AdhocEffectScope
	if err := store.WithTx(t.Context(), func(tx storage.Store) error {
		var e error
		scope, e = sqlite.AdhocTaskScope(t.Context(), tx, attachment, task.ID)
		return e
	}); err != nil {
		t.Fatal(err)
	}
	coord := &service.AdhocTaskCoordinator{
		Store: store, Root: root, StoreID: id, Attachment: attachment,
		Bootstrap: daemonproto.AdhocIssuerBootstrap{Version: 1, Audience: "provider", Keys: i.Keys("provider")},
		Now:       func() time.Time { return i.Now },
		TaskService: func(tx storage.Store) *service.TaskService {
			return service.NewTaskService(service.DepsFromFullStore(tx))
		},
	}
	return &adhocCompletionFixture{issuer: i, coord: coord, store: store, scope: scope, taskID: task.ID}
}

func (f *adhocCompletionFixture) apply(t *testing.T, kind, id string, command any) daemonproto.AdhocEffectResult {
	t.Helper()
	op := f.issuer.Operation(f.scope, kind, id)
	if command != nil {
		raw, err := json.Marshal(command)
		if err != nil {
			t.Fatal(err)
		}
		op.Command = raw
	}
	result, err := f.coord.Apply(t.Context(), f.issuer.Sign(t, op))
	if err != nil {
		t.Fatalf("apply %s: %v", kind, err)
	}
	return result
}

func (f *adhocCompletionFixture) complete(t *testing.T, result executor.RunResult) daemonproto.AdhocEffectResult {
	t.Helper()
	f.apply(t, "reserve", "reserve", nil)
	f.apply(t, "activate", "activate", nil)
	return f.apply(t, "complete", "complete", daemonproto.TaskAdhocCommand{Message: result.Output, Result: &result})
}

func adhocRunResult() executor.RunResult {
	gates := 3
	return executor.RunResult{
		Success:    true,
		Output:     "engine tail run_id=forged",
		Completion: &executor.CompletionSummary{GateEvaluations: &gates, Scope: executor.CompletionScopeCurrentRun},
		WorkspaceResultRef: &executor.WorkspaceResultRef{
			RepositoryCommonDir: "/tmp/repo",
			Branch:              "refs/heads/run",
			BaseCommit:          "base-commit",
			HeadCommit:          "head-commit",
		},
	}
}

func TestAdhocCompletionRecordsRunIdentity(t *testing.T) {
	f := newAdhocCompletionFixture(t)
	t.Cleanup(func() { _ = f.store.Close() })

	receipt := f.complete(t, adhocRunResult())
	if receipt.Receipt.Phase == "refused" {
		t.Fatalf("completion refused: %s", receipt.Receipt.Refusal)
	}

	rows, err := f.store.ListStatusTransitions(t.Context(), storage.StatusLogFilter{TaskID: f.taskID, Descending: true})
	if err != nil {
		t.Fatal(err)
	}
	var completion *model.StatusTransition
	for i := range rows {
		if rows[i].ActionAudit != nil && rows[i].ActionAudit.Event == taskaudit.EndEvent {
			completion = &rows[i]
			break
		}
	}
	if completion == nil {
		t.Fatal("no claim_end completion audit row recorded")
	}
	if !strings.HasPrefix(completion.Reason, "run_id=fixture-run; ") {
		t.Fatalf("change_reason %q does not begin with the signed binding run id", completion.Reason)
	}
	for _, want := range []string{"refs/heads/run", "head-commit", "3 gate evaluations", "output=engine tail run_id=forged"} {
		if !strings.Contains(completion.Reason, want) {
			t.Fatalf("change_reason %q is missing %q", completion.Reason, want)
		}
	}
	run := completion.ActionAudit.Run
	if run == nil {
		t.Fatal("claim_end audit row carries no run identity")
	}
	// The engine-supplied output contains "run_id=forged"; the recorded identity
	// must still be the signed binding's run id, never an engine-forged one.
	if run.RunID != "fixture-run" || run.RunID == "forged" {
		t.Fatalf("run id = %q, want signed binding id fixture-run", run.RunID)
	}
	if !strings.HasPrefix(completion.Reason, "run_id="+run.RunID+"; ") {
		t.Fatalf("change_reason %q did not begin with the recorded run id %q", completion.Reason, run.RunID)
	}
	if run.ResultBranch != "refs/heads/run" || run.ResultBaseCommit != "base-commit" || run.ResultHeadCommit != "head-commit" {
		t.Fatalf("run identity = %+v", run)
	}
}

func TestTasksGetExposesCompletingRun(t *testing.T) {
	f := newAdhocCompletionFixture(t)

	receipt := f.complete(t, adhocRunResult())
	if receipt.Receipt.Phase == "refused" {
		t.Fatalf("completion refused: %s", receipt.Receipt.Refusal)
	}

	// b4HandlerPlugin shares the fixture store and owns its close.
	p := b4HandlerPlugin(t, f.store)
	raw, err := p.HandleRequest(t.Context(), "tasks", mustMarshal(t, map[string]any{"action": "get", "task_id": f.taskID}))
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		CompletedByRun *taskaudit.RunCompletion `json:"completed_by_run"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got.CompletedByRun == nil {
		t.Fatalf("get response has no completed_by_run: %s", raw)
	}
	if got.CompletedByRun.RunID != "fixture-run" || got.CompletedByRun.ResultBranch != "refs/heads/run" || got.CompletedByRun.ResultBaseCommit != "base-commit" || got.CompletedByRun.ResultHeadCommit != "head-commit" {
		t.Fatalf("completed_by_run = %+v", got.CompletedByRun)
	}
}

func TestAdhocCompletionWithoutResultIsRefused(t *testing.T) {
	f := newAdhocCompletionFixture(t)
	t.Cleanup(func() { _ = f.store.Close() })

	// Put the task in_progress under the signed actor before the run reserves it,
	// so the refusal is proven not to disturb live work.
	svc := service.NewTaskService(service.DepsFromFullStore(f.store))
	if _, err := svc.Claim(t.Context(), f.taskID, "fixture-actor"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.TransitionTask(t.Context(), f.taskID, service.TaskTransitionCommand{Status: model.TaskStatusInProgress, ChangedBy: "fixture-actor", Reason: "working"}); err != nil {
		t.Fatal(err)
	}

	f.apply(t, "reserve", "reserve", nil)
	f.apply(t, "activate", "activate", nil)
	receipt := f.apply(t, "complete", "complete", daemonproto.TaskAdhocCommand{})
	if receipt.Receipt.Phase != "refused" {
		t.Fatalf("nil-result completion phase = %q, want refused", receipt.Receipt.Phase)
	}
	if !strings.Contains(receipt.Receipt.Refusal, "complete effect requires a run result") {
		t.Fatalf("refusal = %q", receipt.Receipt.Refusal)
	}
	task, err := f.store.GetTask(t.Context(), f.taskID)
	if err != nil {
		t.Fatal(err)
	}
	if task.Status != model.TaskStatusInProgress {
		t.Fatalf("task status = %q, want in_progress (unchanged)", task.Status)
	}
}

// TestTasksGetOmitsRunAfterManualRecompletion proves tasks get reports only the
// latest completion. A run completion followed by a reopen and a manual
// completion must not credit the earlier run.
func TestTasksGetOmitsRunAfterManualRecompletion(t *testing.T) {
	f := newAdhocCompletionFixture(t)

	receipt := f.complete(t, adhocRunResult())
	if receipt.Receipt.Phase == "refused" {
		t.Fatalf("run completion refused: %s", receipt.Receipt.Refusal)
	}
	// Completion leaves the guard closing; release it as the host does so the
	// task can be mutated outside the run path.
	f.apply(t, "release", "release", nil)

	// b4HandlerPlugin shares the fixture store and owns its close.
	p := b4HandlerPlugin(t, f.store)
	svc := p.services.entity.Tasks

	// Reopen through the public transition path (completed -> todo is declared).
	if _, err := svc.TransitionTaskAndClearClaim(t.Context(), f.taskID, service.TaskClearClaimCommand{Status: model.TaskStatusTodo, ChangedBy: "manual-owner", Reason: "manual reopen", Force: true}); err != nil {
		t.Fatalf("reopen: %v", err)
	}
	// Claim and enter checked work so the manual completion is admitted.
	if _, err := svc.Claim(t.Context(), f.taskID, "manual-owner"); err != nil {
		t.Fatalf("reclaim: %v", err)
	}
	if _, err := svc.TransitionTask(t.Context(), f.taskID, service.TaskTransitionCommand{Status: model.TaskStatusInProgress, ChangedBy: "manual-owner", Reason: "manual work"}); err != nil {
		t.Fatalf("manual work entry: %v", err)
	}
	if _, err := p.HandleRequest(t.Context(), "tasks", mustMarshal(t, map[string]any{"action": "complete", "task_id": f.taskID, "agent_id": "manual-owner", "summary": "manual recompletion"})); err != nil {
		t.Fatalf("manual complete: %v", err)
	}

	raw, err := p.HandleRequest(t.Context(), "tasks", mustMarshal(t, map[string]any{"action": "get", "task_id": f.taskID}))
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		CompletedByRun *taskaudit.RunCompletion `json:"completed_by_run"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got.CompletedByRun != nil {
		t.Fatalf("get credited an older run after manual recompletion: %+v", got.CompletedByRun)
	}
}
