package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/queuepayload"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"
)

func TestPoolWorkerLeaseWithSymlinkRoot(t *testing.T) {
	store, root := newEscalateCrashStore(t)
	physical, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(t.TempDir(), "checkout")
	if err := os.Symlink(physical, alias); err != nil {
		t.Fatal(err)
	}
	b := newEscalateCrashBackend(t, store, physical)
	host := daemonproto.ProcessHostIdentity{ScopeID: strings.Repeat("a", 64), BootID: strings.Repeat("b", 64)}
	b.captureProcessHost = func(context.Context) (daemonproto.ProcessHostIdentity, error) { return host, nil }
	const owner = "alias-worker"
	redispatchRaceMustCall(t, b.handleRegister, bindingRegisterParams(owner, alias))
	project, err := store.CreateProject(t.Context(), model.CreateProject{Name: "symlink pool entry"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := store.CreateTask(t.Context(), model.CreateTask{ProjectID: project.ID, Title: "symlink pool entry", Status: string(model.TaskStatusTodo)})
	if err != nil {
		t.Fatal(err)
	}
	run := poolidentity.Admission()
	if err := b.ownerLeaser().Enqueue(t.Context(), sqlite.QueueTaskRecord{
		AdmissionKey: poolidentity.Key(), Run: run, TaskID: task.ID, ProjectRoot: physical, RawPayload: []byte(`{"required_engine":"engine"}`),
	}); err != nil {
		t.Fatal(err)
	}
	raw := redispatchRaceMustCall(t, b.handleLease, daemonproto.WorkerLeaseParams{
		ProcessDrainVersion: 1, ProcessHost: host, RunContractVersion: daemonproto.RunContractVersion,
	})
	lease, err := daemonproto.DecodeWorkerLeaseForRecovery(raw)
	if err != nil || lease.TaskID != task.ID || lease.Run.RunID != run.RunID {
		t.Fatalf("grant for symlink-bound worker: %+v, %v", lease, err)
	}
	binding := characterizationBinding(lease)
	redispatchRaceMustCall(t, b.handleExecutionLock, hostproto.LockParams{WorkerExecutionBinding: binding, TaskID: lease.TaskID, LockerID: owner})
}

func TestPoolReadyForImplementationRunEntry(t *testing.T) {
	for _, tc := range []struct {
		name, approval string
		preclaimed     bool
		foreignCaller  bool
	}{
		{name: "attested", approval: model.DesignApprovalAttestation},
		{name: "operator_override", approval: model.DesignApprovalOperatorOverride},
		{name: "todo_claim"},
		{name: "already_claimed", approval: model.DesignApprovalAttestation, preclaimed: true},
		{name: "non_owner", approval: model.DesignApprovalAttestation, foreignCaller: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			const owner = "design-author"
			store, root := newEscalateCrashStore(t)
			b := newEscalateCrashBackend(t, store, root)
			host := daemonproto.ProcessHostIdentity{ScopeID: strings.Repeat("a", 64), BootID: strings.Repeat("b", 64)}
			b.captureProcessHost = func(context.Context) (daemonproto.ProcessHostIdentity, error) { return host, nil }
			redispatchRaceMustCall(t, b.handleRegister, bindingRegisterParams(owner, root))
			tasks := newRootTaskService(store, root)
			project, err := store.CreateProject(ctx, model.CreateProject{Name: "pool entry"})
			if err != nil {
				t.Fatal(err)
			}
			startStatus := model.TaskStatusTodo
			if tc.approval != "" {
				startStatus = model.TaskStatusNeedsDesign
			}
			task, err := tasks.Create(ctx, model.CreateTask{ProjectID: project.ID, Title: "pool entry", Status: string(startStatus), NeedsDesign: tc.approval != ""})
			if err != nil {
				t.Fatal(err)
			}
			var approvalID string
			if tc.approval != "" {
				approvalID = seedBridgeDesignApproval(t, store, tasks, task.ID, owner, tc.approval)
				startStatus = model.TaskStatusReadyForImplementation
			}
			if tc.preclaimed {
				if _, err := tasks.Claim(ctx, task.ID, owner); err != nil {
					t.Fatal(err)
				}
				startStatus = model.TaskStatusClaimed
			}
			task, err = tasks.Get(ctx, task.ID)
			if err != nil || task.Status != startStatus {
				t.Fatalf("before lease: task=%+v err=%v, want %s", task, err, startStatus)
			}
			payload, err := queuepayload.EncodeQueuePayload(queuepayload.Spec{
				RequiredEngine: "engine",
				Workflow:       &executor.WorkflowSpec{ProcessName: model.TaskProcessName, StartState: "ready_for_implementation", TargetState: "completed"},
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := b.ownerLeaser().Enqueue(ctx, sqlite.QueueTaskRecord{
				AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), TaskID: task.ID, ProjectRoot: root, RawPayload: payload,
			}); err != nil {
				t.Fatal(err)
			}
			raw := redispatchRaceMustCall(t, b.handleLease, daemonproto.WorkerLeaseParams{
				ProcessDrainVersion: 1, ProcessHost: host, RunContractVersion: daemonproto.RunContractVersion,
			})
			var lease daemonproto.WorkerLeaseResult
			if err := json.Unmarshal(raw, &lease); err != nil {
				t.Fatal(err)
			}
			binding := characterizationBinding(lease)
			redispatchRaceMustCall(t, b.handleExecutionLock, hostproto.LockParams{
				WorkerExecutionBinding: binding, TaskID: task.ID, LockerID: owner,
			})
			before, err := tasks.Get(ctx, task.ID)
			if err != nil || before.Status != model.TaskStatusClaimed || before.ClaimedBy != owner {
				t.Fatalf("after lock: task=%+v err=%v, want owned claim", before, err)
			}

			enter := func(from, state string) error {
				_, err := b.handleWorkflowState(ctx, daemonDesignParams(t, hostproto.BoundWorkerWorkflowStateParams{
					WorkerExecutionBinding:    binding,
					WorkerWorkflowStateParams: daemonproto.WorkerWorkflowStateParams{LeaseToken: lease.LeaseToken, From: from, State: state},
				}))
				return err
			}
			const ready = "ready_for_implementation"
			if tc.foreignCaller {
				// Exercise the same producer with the live run and a different actor.
				// The worker handler itself always supplies the registered identity.
				bound := executor.WithLeaseBinding(ctx, executor.LeaseBinding{
					TaskID: task.ID, Run: lease.Run, ExecutionID: lease.ExecutionID, Lease: *binding.Lease,
				})
				_, err := enterWorkflowState(bound, tasks, task.ID, "other-worker", "", ready)
				var mismatch *service.TaskOwnerMismatch
				if !errors.As(err, &mismatch) {
					t.Fatalf("foreign caller: want owner mismatch, got %v", err)
				}
				return
			}
			err = enter("", ready)
			if tc.approval == "" || tc.preclaimed {
				if err == nil || !strings.Contains(err.Error(), "out of order") {
					t.Fatalf("entry without a claim from this run: want out of order, got %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("approved pool start refused: %v", err)
			}
			after, err := tasks.Get(ctx, task.ID)
			if err != nil || after.Status != before.Status || after.ClaimedBy != before.ClaimedBy || !after.UpdatedAt.Equal(before.UpdatedAt) {
				t.Fatalf("initial entry must leave claim untouched: before=%+v after=%+v err=%v", before, after, err)
			}
			if err := enter(ready, "claimed"); err != nil {
				t.Fatal(err)
			}
			if err := enter("claimed", "in_progress"); err != nil {
				t.Fatal(err)
			}
			history, err := tasks.ListStatusTransitions(ctx, storage.StatusLogFilter{TaskID: task.ID, Descending: true, Limit: 1})
			if err != nil {
				t.Fatal(err)
			}
			if len(history) != 1 || history[0].ToStatus != "in_progress" || history[0].ActionAudit == nil || history[0].ActionAudit.DesignApproval == nil {
				t.Fatalf("implementation entry lacks evaluated approval: %+v", history)
			}
			approval := history[0].ActionAudit.DesignApproval
			if approval.Source != tc.approval || approval.ReceiptID != approvalID {
				t.Fatalf("implementation entry recorded unexpected approval: %+v", approval)
			}
		})
	}
}
