package worker

import (
	"context"
	"errors"
	"os"
	"slices"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
)

func TestResumeCleanupCauseOnlyLeaseLossRetainsCheckpoint(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_RUNTIME_DIR", t.TempDir())
	for _, nilStore := range []bool{false, true} {
		name := "store"
		if nilStore {
			name = "nil-store"
		}
		t.Run(name, func(t *testing.T) {
			cp := validCheckpoint(t)
			store := newResumeMockCheckpointStore()
			store.add(cp)
			loop := newWorkerLoopForResume(&resumeMockBackend{}, nil, store)
			if nilStore {
				loop.SetCheckpointStore(nil)
			}
			ctx, cancel := context.WithCancelCause(executor.WithLeaseLossGuard(context.Background(), cleanupLossGuard{}))
			lost := &executor.LeaseLostError{Loss: executor.LeaseLoss{Reason: executor.LeaseLossExpired}}
			cancel(lost)
			if executor.LeaseLossFromContext(ctx) != lost || executor.LeaseLossFromContext(context.WithoutCancel(ctx)) != nil {
				t.Fatal("cause-only loss setup failed")
			}
			before := executor.GlobalCheckpointMetrics.DeleteTotal.Load()
			if loop.cleanupCheckpoint(ctx, cp.TaskID) {
				t.Error("lease loss falsely confirmed checkpoint clearance")
			}
			if store.deleteCount != 0 || store.count() != 1 {
				t.Errorf("lost cleanup entered store: deletes=%d rows=%d", store.deleteCount, store.count())
			}
			if delta := executor.GlobalCheckpointMetrics.DeleteTotal.Load() - before; delta != 0 {
				t.Errorf("DeleteTotal delta = %d, want 0", delta)
			}
		})
	}
}

func TestPartialWorkspaceCheckpointCleanupUsesOriginalContext(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_RUNTIME_DIR", t.TempDir())
	for _, arm := range []string{"healthy", "ordinary-cancellation", "cause-only-loss"} {
		t.Run(arm, func(t *testing.T) {
			ctx, cancel := context.WithCancelCause(executor.WithLeaseLossGuard(context.Background(), cleanupLossGuard{}))
			defer cancel(nil)
			backend := &confirmedLossBackend{lose: func() {
				switch arm {
				case "ordinary-cancellation":
					cancel(context.Canceled)
				case "cause-only-loss":
					cancel(&executor.LeaseLostError{Loss: executor.LeaseLoss{Reason: executor.LeaseLossExpired}})
				}
			}}
			p := &workflowCleanupProvisioner{dispositionGuardProvider: dispositionGuardProvider{wfMockProvisioner: wfMockProvisioner{rootDir: t.TempDir()}}}
			runner := NewWorkflowRunner(backend, nil, p, nil)
			runner.workspaceRecovery = executor.NewWorkspaceRecoveryState(true)
			store := &workflowCleanupStore{resumeMockCheckpointStore: newResumeMockCheckpointStore()}
			lease := terminalLease()
			store.add(terminalCheckpoint(lease.TaskID, lease.LeaseToken, p.rootDir))
			store.beforeDelete = func(deleteCtx context.Context) {
				if len(backend.failCalls) != 1 {
					t.Error("delete preceded Fail acknowledgment")
				}
				deadline, ok := deleteCtx.Deadline()
				if deleteCtx.Err() != nil || !ok || time.Until(deadline) <= 0 || time.Until(deadline) > executor.TerminalDrainBudget {
					t.Error("delete lacks bounded detached context")
				}
			}
			runner.SetCheckpointStore(store)
			before := executor.GlobalCheckpointMetrics.DeleteTotal.Load()
			finalizer := runner.newFinalizer(ctx, lease)
			finalizer.SetWorkspace(&executor.Workspace{RootDir: p.rootDir})
			reason := workflowFailureReason(errors.New("allocation failed"))
			err := finalizer.Finalize(ctx, executor.Finalization{Payload: executor.TerminalPayload{Kind: executor.TerminalReportFail, Reason: reason}, CleanupErrorsFatal: true, AcceptedResult: &executor.HandledRunError{Reason: reason}})
			assertHandled(t, err)
			if len(backend.failCalls) != 1 || len(backend.completeCalls)+len(backend.escalateCalls) != 0 {
				t.Error("partial failure reported more than once")
			}
			if arm == "cause-only-loss" {
				if !errors.Is(context.Cause(ctx), executor.ErrLeaseLost) {
					t.Fatal("late loss did not apply")
				}
				if store.deletes != 0 || store.count() != 1 || p.cleanedUp != 0 || slices.Contains(p.values, executor.WorktreeCleanupReady) {
					t.Errorf("late loss admitted cleanup: deletes=%d rows=%d cleanups=%d dispositions=%v", store.deletes, store.count(), p.cleanedUp, p.values)
				}
				if _, err := os.Stat(p.rootDir); err != nil {
					t.Errorf("workspace removed: %v", err)
				}
				if delta := executor.GlobalCheckpointMetrics.DeleteTotal.Load() - before; delta != 0 {
					t.Errorf("DeleteTotal delta = %d, want 0", delta)
				}
			} else {
				if store.deletes != 1 || store.count() != 0 || p.cleanedUp != 1 {
					t.Errorf("acknowledged failure retained material: deletes=%d rows=%d cleanups=%d", store.deletes, store.count(), p.cleanedUp)
				}
				if _, err := os.Stat(p.rootDir); !os.IsNotExist(err) {
					t.Errorf("workspace retained: %v", err)
				}
				if delta := executor.GlobalCheckpointMetrics.DeleteTotal.Load() - before; delta != 1 {
					t.Errorf("DeleteTotal delta = %d, want 1", delta)
				}
			}
		})
	}
}
