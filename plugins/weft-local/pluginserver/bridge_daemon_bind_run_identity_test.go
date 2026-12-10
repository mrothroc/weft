package pluginserver

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
)

// A lease with no run identity must be refused before it can write work-session
// metadata that a later saved-grant check would reject.
func TestReviewBindExecutionRefusesMissingRunIdentity(t *testing.T) {
	t.Parallel()
	store, root := newEscalateCrashStore(t)
	b := newEscalateCrashBackend(t, store, root)
	ctx := t.Context()
	project, err := service.NewProjectService(store).Create(ctx, model.CreateProject{Name: "missing run identity"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := b.ownerTaskSvc().Create(ctx, model.CreateTask{ProjectID: project.ID, Title: "missing run", Status: string(model.TaskStatusTodo)})
	if err != nil {
		t.Fatal(err)
	}
	session, _, err := service.NewWorkSessionService(store).BeginOrResume(ctx, model.BeginWorkSession{AgentID: "daemon:enqueue", TaskID: task.ID, RepoRoot: root, ExecutionSource: "daemon.enqueue"})
	if err != nil {
		t.Fatal(err)
	}
	spec := json.RawMessage(fmt.Sprintf(`{"context":{"extra":{"work_session_id":%q}}}`, session.ID))
	lease := executor.TaskLease{TaskID: task.ID, LeaseToken: "row", LeaseGeneration: "1", TaskSpec: spec}
	if err := b.bindExecutionForOwner(ctx, &lease, "row", "1", b.ownerID(), root); !errors.Is(err, executor.ErrInvalidRunBinding) {
		t.Fatalf("missing run identity was not refused as invalid run binding: %v", err)
	}
	persisted, err := store.GetWorkSession(ctx, session.ID)
	if err != nil {
		t.Fatal(err)
	}
	if attempt, ok := persisted.Metadata["run_attempt"]; ok {
		t.Fatalf("missing run identity wrote work-session metadata: run_attempt=%q", attempt)
	}
	if lease.ExecutionID != "" {
		t.Fatalf("refused binding still minted an execution id: %s", lease.ExecutionID)
	}
}

// The explicit session must persist the binding through bindExecutionForOwner.
// This path requires a write transaction even though a sessionless bind does no SQL.
func TestWorkerBridgeAdoptsExistingExecutionID(t *testing.T) {
	for _, id := range []string{"provider-grant:opaque", ""} {
		f := newPreparationFixture(t)
		backend := f.b
		ref := executor.LeaseRef{Token: "lease", Generation: "1"}
		lease := executor.TaskLease{
			TaskID: f.task, LeaseToken: ref.Token, LeaseGeneration: ref.Generation, ExecutionID: id,
			TaskSpec: json.RawMessage(fmt.Sprintf(`{"context":{"extra":{"work_session_id":%q}}}`, f.session)),
			Run:      executor.RunBinding{RunID: "run", Attempt: 1, DispatchedAt: time.Now().UTC(), Placement: "pool", Lease: ref},
		}
		if err := backend.bindExecution(t.Context(), &lease, "row", "1"); err != nil {
			t.Fatal(err)
		}
		if lease.ExecutionID == "" || id != "" && lease.ExecutionID != id {
			t.Fatalf("execution ID = %q, supplied %q", lease.ExecutionID, id)
		}
		if got := backend.executions[lease.ExecutionID].binding.ExecutionID; got != lease.ExecutionID {
			t.Fatalf("captured execution ID = %q, want %q", got, lease.ExecutionID)
		}
		session, err := f.store.GetWorkSession(t.Context(), f.session)
		if err != nil {
			t.Fatal(err)
		}
		if got := session.Metadata["lease_execution_id"]; got != lease.ExecutionID {
			t.Fatalf("stored execution ID = %q, want %q", got, lease.ExecutionID)
		}
	}
}
