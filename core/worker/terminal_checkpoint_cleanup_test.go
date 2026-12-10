package worker

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
)

type workflowCleanupProvisioner struct{ dispositionGuardProvider }

func (p *workflowCleanupProvisioner) Cleanup(_ context.Context, ws *executor.Workspace) error {
	p.cleanedUp++
	return os.RemoveAll(ws.RootDir)
}

type workflowCleanupStore struct {
	*resumeMockCheckpointStore
	beforeDelete func(context.Context)
	deleteErr    error
	deletes      int
}

func (s *workflowCleanupStore) DeleteCheckpoint(ctx context.Context, id string) error {
	s.deletes++
	if s.beforeDelete != nil {
		s.beforeDelete(ctx)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.deleteErr != nil {
		return s.deleteErr
	}
	return s.resumeMockCheckpointStore.DeleteCheckpoint(ctx, id)
}

func TestWorkflowTerminalCheckpointCleanupAfterCancellation(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", t.TempDir())
	for _, outcome := range []string{"complete", "handled-fail"} {
		t.Run(outcome, func(t *testing.T) {
			lease := terminalLease()
			if outcome == "handled-fail" {
				lease.Workflow.ProcessYAML = strings.ReplaceAll(terminalProcess, "terminal_kind: success", "terminal_kind: failure")
			}
			p := &workflowCleanupProvisioner{dispositionGuardProvider: dispositionGuardProvider{wfMockProvisioner: wfMockProvisioner{rootDir: t.TempDir()}}}
			acknowledged := false
			backend := &reportBackend{report: func(kind, token string) error { acknowledged = true; return nil }}
			runner := NewWorkflowRunner(backend, func(string) (executor.RuntimeEngine, error) { return &wfMockEngine{}, nil }, p, approvingGates())
			ctx, cancel := context.WithCancel(executor.WithLeaseBinding(context.Background(), executor.LeaseBinding{TaskID: lease.TaskID, ExecutionID: "cleanup-run"}))
			defer cancel()
			store := &workflowCleanupStore{resumeMockCheckpointStore: newResumeMockCheckpointStore()}
			store.add(terminalCheckpoint(lease.TaskID, lease.LeaseToken, p.rootDir))
			store.beforeDelete = func(deleteCtx context.Context) {
				if !acknowledged {
					t.Error("delete preceded terminal acknowledgment")
				}
				cancel()
				<-ctx.Done()
				if binding, ok := executor.LeaseBindingFromContext(deleteCtx); !ok || binding.ExecutionID != "cleanup-run" {
					t.Error("cleanup lost execution binding")
				}
				deadline, ok := deleteCtx.Deadline()
				if !ok || time.Until(deadline) <= 0 || time.Until(deadline) > 5*time.Second {
					t.Error("checkpoint cleanup lacks bounded live deadline")
				}
			}
			runner.SetCheckpointStore(store)
			err := runner.RunWorkflow(ctx, lease)
			if outcome == "complete" && err != nil {
				t.Errorf("RunWorkflow: %v", err)
			}
			if outcome == "handled-fail" {
				assertHandled(t, err)
			}
			if store.count() != 0 {
				t.Error("confirmed terminal cancellation retained checkpoint")
			}
			if !slices.Contains(p.values, executor.WorktreeCleanupReady) {
				t.Errorf("cleanup-ready evidence missing: %v", p.values)
			}
			if _, err := os.Stat(p.rootDir); !os.IsNotExist(err) {
				t.Errorf("confirmed terminal cancellation retained workspace: %v", err)
			}
		})
	}
}

type cleanupLossGuard struct{ err error }

func (g cleanupLossGuard) LossError() error { return g.err }

func TestWorkflowTerminalCheckpointCleanupLossAndFailure(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", t.TempDir())
	for _, arm := range []string{"healthy", "guard-loss", "cause-only-loss", "delete-failure", "budget-expiry"} {
		t.Run(arm, func(t *testing.T) {
			p := &workflowCleanupProvisioner{dispositionGuardProvider: dispositionGuardProvider{wfMockProvisioner: wfMockProvisioner{rootDir: t.TempDir()}}}
			runner := NewWorkflowRunner(&wfMockBackend{}, nil, p, approvingGates())
			runner.workspaceRecovery = executor.NewWorkspaceRecoveryState(true)
			runner.workspaceRecovery.TerminalConfirmed()
			store := &workflowCleanupStore{resumeMockCheckpointStore: newResumeMockCheckpointStore()}
			store.add(terminalCheckpoint("cleanup-task", "token", p.rootDir))
			runner.SetCheckpointStore(store)
			ctx := context.Background()
			lost := &executor.LeaseLostError{Loss: executor.LeaseLoss{Reason: executor.LeaseLossExpired}}
			switch arm {
			case "guard-loss":
				ctx = executor.WithLeaseLossGuard(ctx, cleanupLossGuard{lost})
			case "cause-only-loss":
				var cancel context.CancelCauseFunc
				ctx, cancel = context.WithCancelCause(executor.WithLeaseLossGuard(ctx, cleanupLossGuard{}))
				cancel(lost)
			case "delete-failure":
				store.deleteErr = errors.New("delete refused")
			case "budget-expiry":
				store.deleteErr = context.DeadlineExceeded
				store.beforeDelete = func(ctx context.Context) {
					if _, ok := ctx.Deadline(); !ok {
						t.Error("checkpoint cleanup budget missing")
						return
					}
					<-ctx.Done()
				}
			}
			cleared := false
			if executor.LeaseLossFromContext(ctx) == nil {
				deleteCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), executor.TerminalDrainBudget)
				cleared = executor.DeleteCheckpointMetered(deleteCtx, runner.checkpointStore, "cleanup-task")
				cancel()
			}
			runner.workspaceRecovery.CheckpointRemoved(cleared)
			if executor.LeaseLossFromContext(ctx) == nil {
				ws := &executor.Workspace{RootDir: p.rootDir}
				allowed, err := runner.workspaceRecovery.PrepareCleanup(ctx, p, ws)
				if err != nil {
					t.Fatal(err)
				}
				if allowed {
					if err := p.Cleanup(ctx, ws); err != nil {
						t.Fatal(err)
					}
				}
			}
			if arm == "healthy" {
				if store.count() != 0 {
					t.Error("healthy cleanup retained checkpoint")
				}
				if _, err := os.Stat(p.rootDir); !os.IsNotExist(err) {
					t.Error("healthy cleanup retained workspace")
				}
			} else {
				if store.count() != 1 {
					t.Error("loss or delete failure removed checkpoint")
				}
				if _, err := os.Stat(p.rootDir); err != nil {
					t.Error("loss or delete failure removed workspace")
				}
				if (arm == "guard-loss" || arm == "cause-only-loss") && store.deletes != 0 {
					t.Error("lease loss entered checkpoint delete")
				}
			}
		})
	}
}

func TestWorkerAcknowledgedWorkflowCleanupAfterDeliveryCancellation(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", t.TempDir())
	w, b := deliveryLoop(t, true, false)
	b.unblock()
	p := &workflowCleanupProvisioner{dispositionGuardProvider: dispositionGuardProvider{wfMockProvisioner: wfMockProvisioner{rootDir: t.TempDir()}}}
	w.provisioner = p
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	store := &workflowCleanupStore{resumeMockCheckpointStore: newResumeMockCheckpointStore()}
	// The execution saves its checkpoint; startup must have no row to resume.
	store.beforeDelete = func(deleteCtx context.Context) {
		d, ok := deleteCtx.Value(deliveryCapabilityKey{}).(*preparedDelivery)
		if !ok {
			t.Error("bound cleanup lost terminal delivery")
			return
		}
		d.handle.mu.Lock()
		confirmed := d.confirmed
		d.handle.mu.Unlock()
		if !confirmed || b.complete.Load() != 1 {
			t.Error("delete preceded confirmed worker delivery")
		}
		d.cancel()
		cancel()
		<-d.ctx.Done()
		<-ctx.Done()
	}
	w.SetCheckpointStore(store)
	if err := w.Run(ctx); err != nil {
		t.Errorf("Run: %v", err)
	}
	if store.count() != 0 {
		t.Error("acknowledged delivery cancellation retained checkpoint")
	}
	if !slices.Contains(p.values, executor.WorktreeCleanupReady) {
		t.Errorf("cleanup-ready evidence missing: %v", p.values)
	}
	if _, err := os.Stat(p.rootDir); !os.IsNotExist(err) {
		t.Errorf("acknowledged delivery cancellation retained workspace: %v", err)
	}
}
