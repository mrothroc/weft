package worker

import (
	"context"
	"errors"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
)

func TestResumeCleanupDetachedContextRetainsLeaseLossGuard(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", t.TempDir())
	cp := validCheckpoint(t)
	// Keep the store unwrapped: the adapter's separate handle check would mask
	// removal of LeaseLossFromContext's value-based check.
	store := newResumeMockCheckpointStore()
	store.add(cp)
	loop := newWorkerLoopForResume(&resumeMockBackend{}, nil, store)
	_, handle, captureErr := loop.captureExecution(context.Background(), &executor.TaskLease{Run: fixtureRun(cp.LeaseToken, cp.LeaseGeneration), TaskID: cp.TaskID, LeaseToken: cp.LeaseToken, LeaseGeneration: cp.LeaseGeneration, ExecutionID: cp.ExecutionID}, nil)
	if captureErr != nil {
		t.Fatal(captureErr)
	}
	defer loop.retireExecution(handle)
	if !handle.Lose(executor.LeaseLossOwnerMismatch, nil) {
		t.Fatal("loss did not apply")
	}
	before := executor.GlobalCheckpointMetrics.DeleteTotal.Load()
	if loop.cleanupCheckpoint(handle.Context(), cp.TaskID) {
		t.Error("detached cleanup accepted checkpoint deletion after loss")
	}
	if store.deleteCount != 0 || store.count() != 1 {
		t.Errorf("lost cleanup entered store: deletes=%d rows=%d", store.deleteCount, store.count())
	}
	if delta := executor.GlobalCheckpointMetrics.DeleteTotal.Load() - before; delta != 0 {
		t.Errorf("lost cleanup incremented DeleteTotal by %d", delta)
	}
	detached := context.WithoutCancel(handle.Context())
	if detached.Err() != nil || context.Cause(detached) != nil {
		t.Error("detached context retained cancellation cause")
	}
	if !errors.Is(executor.LeaseLossFromContext(detached), executor.ErrLeaseLost) {
		t.Error("detached context lost the captured lease guard")
	}
}

func TestResumeCleanupSurvivesOrdinaryCancellation(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", t.TempDir())
	cp := validCheckpoint(t)
	store := &workflowCleanupStore{resumeMockCheckpointStore: newResumeMockCheckpointStore()}
	store.add(cp)
	loop := newWorkerLoopForResume(&resumeMockBackend{}, nil, store)
	type markerKey struct{}
	binding := executor.LeaseBinding{TaskID: cp.TaskID, ExecutionID: cp.ExecutionID}
	ctx := executor.WithLeaseBinding(context.WithValue(context.Background(), markerKey{}, "retained"), binding)
	ctx, cancel := context.WithCancel(executor.WithLeaseLossGuard(ctx, cleanupLossGuard{}))
	cancel()
	store.beforeDelete = func(deleteCtx context.Context) {
		if deleteCtx.Err() != nil || deleteCtx.Value(markerKey{}) != "retained" {
			t.Error("cleanup context canceled or lost values")
		}
		if got, ok := executor.LeaseBindingFromContext(deleteCtx); !ok || !got.Equal(binding) {
			t.Error("cleanup lost lease binding")
		}
		deadline, ok := deleteCtx.Deadline()
		if !ok || time.Until(deadline) <= 0 || time.Until(deadline) > executor.TerminalDrainBudget {
			t.Error("cleanup lacks bounded live deadline")
		}
	}
	before := executor.GlobalCheckpointMetrics.DeleteTotal.Load()
	if !loop.cleanupCheckpoint(ctx, cp.TaskID) || store.deletes != 1 || store.count() != 0 {
		t.Error("ordinary cancellation blocked checkpoint cleanup")
	}
	if delta := executor.GlobalCheckpointMetrics.DeleteTotal.Load() - before; delta != 1 {
		t.Errorf("DeleteTotal delta = %d, want 1", delta)
	}
}
