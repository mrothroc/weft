package pluginserver

// TestSchedulerGateEvaluation_* — the identity measurement AC1 depends on.
//
// The scheduler path's gate-evaluation audit write was previously refused 100%
// of the time because the actor that RECORDED the disposition did not match the
// actor that HELD the claim:
//   - the claim is stamped `schedulerAgentID` ("daemon") by
//     newDaemonSchedulerBackend → newTaskClaimAdapter(..., schedulerAgentID, ...)
//     → SDLCQueueProvider.Lease
//   - the old recorder path went through the WORKER backend, which records
//     under b.ownerID() ("weft-local-worker", defaultPlaceholderWorkerID)
//   - service.TaskService.RecordGateEvaluation refuses with model.ErrForbidden
//     unless task.ClaimedBy == agentID
//
// These tests MEASURE the fix rather than deriving it from the call graph: they
// drive the real daemonSchedulerBackend.handleGateEvaluation with a real
// TaskService over a temp SQLite store, claiming the task exactly the way the
// scheduler path claims it. The positive arm proves the row LANDS; the negative
// arm proves the guard is still LIVE (a different agent is still refused). The
// negative is what distinguishes "we fixed our identity" from "we weakened the
// check" — the positive arm alone would pass if the guard had been disabled.

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/internal/daemon"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	pluginsqlite "wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

// newSchedulerGateEvalBackend builds a real daemonSchedulerBackend over a temp
// store, plus the TaskService and store the test asserts against.
func newSchedulerGateEvalBackend(t *testing.T) (*daemonSchedulerBackend, *service.TaskService, *pluginsqlite.SQLiteStore, string) {
	t.Helper()
	tmpDir := t.TempDir()
	store, err := pluginsqlite.New(filepath.Join(tmpDir, "test.db"), tmpDir, false)
	if err != nil {
		t.Fatalf("sqlite.New: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	plugin, err := weftlocal.New("", weftlocal.WithStore(store), weftlocal.WithProjectRoot(tmpDir))
	if err != nil {
		t.Fatalf("weftlocal.New: %v", err)
	}
	t.Cleanup(func() { _ = plugin.Close() })

	backend, err := newDaemonSchedulerBackend(plugin)
	if err != nil {
		t.Fatalf("newDaemonSchedulerBackend: %v", err)
	}

	taskSvc := service.NewTaskService(service.DepsFromFullStore(store))
	project, err := store.CreateProject(context.Background(), model.CreateProject{Name: "scheduler gate evaluation identity test"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	return backend, taskSvc, store, project.ID
}

// newSchedulerGateEvalTask creates a task and claims it as claimAgent.
func newSchedulerGateEvalTask(t *testing.T, ctx context.Context, taskSvc *service.TaskService, projectID, title, claimAgent string) string {
	t.Helper()
	task, err := taskSvc.Create(ctx, model.CreateTask{
		ProjectID: projectID,
		Title:     title,
		Status:    string(model.TaskStatusTodo),
	})
	if err != nil {
		t.Fatalf("Create task: %v", err)
	}
	if claimAgent != "" {
		if _, err := taskSvc.Claim(ctx, task.ID, claimAgent); err != nil {
			t.Fatalf("Claim as %q: %v", claimAgent, err)
		}
	}
	return task.ID
}

// countGateEvaluationRows counts the audit rows the handler appended.
func countGateEvaluationRows(t *testing.T, ctx context.Context, store *pluginsqlite.SQLiteStore, taskID string) int {
	t.Helper()
	rows, err := store.ListTaskProgress(ctx, storage.TaskProgressFilter{TaskID: taskID})
	if err != nil {
		t.Fatalf("ListTaskProgress(%s): %v", taskID, err)
	}
	n := 0
	for _, row := range rows {
		var notes struct {
			Kind string `json:"kind"`
		}
		if err := json.Unmarshal([]byte(row.Notes), &notes); err != nil {
			// Non-JSON progress notes (engine output flushes) are not gate
			// evaluation rows; skip rather than fail.
			continue
		}
		if notes.Kind == "gate_evaluation" {
			n++
		}
	}
	return n
}

// TestSchedulerGateEvaluation_RecordsUnderClaimStampedIdentity is the POSITIVE
// arm: a task claimed the way the scheduler path claims it (schedulerAgentID)
// accepts the disposition and the audit row lands.
func TestSchedulerGateEvaluation_RecordsUnderClaimStampedIdentity(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	backend, taskSvc, store, projectID := newSchedulerGateEvalBackend(t)

	taskID := newSchedulerGateEvalTask(t, ctx, taskSvc, projectID, "scheduler-owned task", "")
	acquisition := grantSchedulerGateEvalTask(t, ctx, taskSvc, store, taskID)

	record := executor.GateEvaluationRecord{
		SchemaVersion:       1,
		EvaluationID:        "eval-positive-1",
		TaskID:              taskID,
		GateName:            "code_review",
		Outcome:             "unavailable",
		PolicyAction:        "escalate",
		UnavailableReason:   "provider_unavailable",
		UnavailabilityClass: "unavailable",
		FromState:           "gate",
		ToState:             "accept",
		Attempt:             1,
	}
	params := fencingCommand(t, hostproto.BindLease(acquisition, daemon.WorkLease{Item: daemon.WorkItem{Key: taskID}}), daemonproto.SchedulerLifecycleCommand{Kind: "gate_evaluation", Record: &record})
	if err := fencingCall(t, backend.handleLifecycleApply, params); err != nil {
		t.Fatalf("valid acquisition gate audit refused: %v", err)
	}

	if got := countGateEvaluationRows(t, ctx, store, taskID); got != 1 {
		t.Errorf("gate evaluation audit rows = %d, want exactly 1", got)
	}
}

// TestSchedulerGateEvaluation_RefusesForeignClaim is the DISCRIMINATING
// NEGATIVE arm: the guard is still live. A task claimed by any other agent must
// still be refused with model.ErrForbidden — this is what proves the fix
// corrected OUR identity rather than weakening the ownership check.
func TestSchedulerGateEvaluation_RefusesForeignClaim(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	backend, taskSvc, store, projectID := newSchedulerGateEvalBackend(t)

	// "weft-local-worker" is defaultPlaceholderWorkerID — the identity the
	// worker backend used to record under, and the observed cause of the
	// original 100% refusal.
	const foreignAgent = "weft-local-worker"
	if foreignAgent == schedulerAgentID {
		t.Fatal("test fixture is degenerate: the foreign agent equals schedulerAgentID, so the negative arm proves nothing")
	}

	taskID := newSchedulerGateEvalTask(t, ctx, taskSvc, projectID, "foreign-owned task", foreignAgent)

	record := executor.GateEvaluationRecord{
		SchemaVersion:       1,
		EvaluationID:        "eval-negative-1",
		TaskID:              taskID,
		GateName:            "code_review",
		Outcome:             "unavailable",
		PolicyAction:        "escalate",
		UnavailableReason:   "provider_unavailable",
		UnavailabilityClass: "unavailable",
		FromState:           "gate",
		ToState:             "accept",
		Attempt:             1,
	}
	params, err := json.Marshal(daemonproto.SchedulerGateEvaluationParams{Record: record})
	if err != nil {
		t.Fatalf("marshal params: %v", err)
	}

	_, handlerErr := backend.handleGateEvaluation(ctx, params)
	if handlerErr == nil {
		t.Fatalf("handleGateEvaluation accepted a claim held by %q; the ownership guard is not live", foreignAgent)
	}

	// ⚠️ The handler error is a *transport.ProtocolError whose Message is TEXT:
	// workerProtocolError stringifies the cause, and the wire cannot carry a Go
	// error chain across a process boundary by design. So errors.Is cannot hold
	// on handlerErr — asserted below so the limitation is measured, not assumed
	// away.
	if errors.Is(handlerErr, model.ErrForbidden) {
		t.Logf("note: handlerErr preserved the sentinel (wire wrap now chains): %v", handlerErr)
	} else {
		t.Logf("handlerErr is text-only at the wire (expected): %v", handlerErr)
	}

	// The SENTINEL assertion therefore runs against the SAME production call the
	// handler makes, with identical arguments — the layer where the chain is
	// preserved and where the guard actually lives.
	svcErr := backend.taskSvc.RecordGateEvaluation(ctx, record.TaskID, schedulerAgentID, record)
	if svcErr == nil {
		t.Fatal("RecordGateEvaluation accepted a foreign claim; the ownership guard is not live")
	}
	if !errors.Is(svcErr, model.ErrForbidden) {
		t.Errorf("RecordGateEvaluation error = %v, want errors.Is(..., model.ErrForbidden)", svcErr)
	}

	if got := countGateEvaluationRows(t, ctx, store, taskID); got != 0 {
		t.Errorf("gate evaluation audit rows = %d, want 0 (a refused write must not record)", got)
	}
}

func TestSchedulerGateErrorPublicRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	backend, svc, store, project := newSchedulerGateEvalBackend(t)
	task := newSchedulerGateEvalTask(t, ctx, svc, project, "gate error", "")
	acquisition := grantSchedulerGateEvalTask(t, ctx, svc, store, task)
	record := executor.GateEvaluationRecord{SchemaVersion: 1, EvaluationID: "error-public-read", TaskID: task, GateName: "check", Outcome: "error", ErrorClass: "malformed_evidence", Diagnostic: "script_path required", PolicyAction: "escalate", Attempt: 1}
	params := fencingCommand(t, hostproto.BindLease(acquisition, daemon.WorkLease{Item: daemon.WorkItem{Key: task}}), daemonproto.SchedulerLifecycleCommand{Kind: "gate_evaluation", Record: &record})
	if err := fencingCall(t, backend.handleLifecycleApply, params); err != nil {
		t.Fatal(err)
	}
	history, err := svc.ListGateEvaluations(ctx, task)
	if err != nil {
		t.Fatal(err)
	}
	if len(history.Records) != 1 {
		t.Fatalf("rows=%v", history.Records)
	}
	encoded, _ := json.Marshal(history.Records[0])
	var fields map[string]any
	_ = json.Unmarshal(encoded, &fields)
	if fields["error_class"] != "malformed_evidence" || fields["diagnostic"] != "script_path required" || fields["outcome"] != "error" {
		t.Fatalf("error fields lost: %s", encoded)
	}
}

func grantSchedulerGateEvalTask(t *testing.T, ctx context.Context, svc *service.TaskService, store *pluginsqlite.SQLiteStore, task string) daemonproto.SchedulerAcquisition {
	t.Helper()
	a, _, err := store.GrantSchedulerAcquisition(ctx, task, store.WorkflowProjectRoot(), schedulerAgentID, time.Minute, time.Now, func(tx storage.Store) error {
		_, err := svc.InTransaction(tx).Claim(ctx, task, schedulerAgentID)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return a
}
