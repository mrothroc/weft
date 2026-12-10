package worker

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

type resumeLossStore struct {
	*resumeMockCheckpointStore
	saves atomic.Int32
}

func (s *resumeLossStore) SaveCheckpoint(ctx context.Context, cp executor.GateCheckpoint) error {
	s.saves.Add(1)
	return s.resumeMockCheckpointStore.SaveCheckpoint(ctx, cp)
}
func TestStartupResumeLossRetainsCheckpointAndCallerContext(t *testing.T) {
	cp := validCheckpoint(t)
	cp.ExecutionID = "resume-run"
	store := &resumeLossStore{resumeMockCheckpointStore: newResumeMockCheckpointStore()}
	store.add(cp)
	backend := &resumeMockBackend{}
	type markerKey struct{}
	parent := context.WithValue(context.Background(), markerKey{}, "caller")
	var calls atomic.Int32
	runner := &resumeCaptureGateRunner{fn: func(ctx context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
		calls.Add(1)
		if ctx.Value(markerKey{}) != "caller" {
			t.Fatal("resume lost caller context")
		}
		binding, ok := executor.LeaseBindingFromContext(ctx)
		if !ok || binding.ExecutionID != cp.ExecutionID {
			t.Fatal("resume missing per-lease binding")
		}
		h := ctx.Value(leaseHandleKey{}).(*LeaseHandle)
		h.Lose(executor.LeaseLossOwnerMismatch, nil)
		return approveResult(names[0]), nil
	}}
	loop := newWorkerLoopForResume(backend, runner, store)
	err := loop.processCheckpoint(parent, &cp)
	if !errors.Is(err, executor.ErrLeaseLost) {
		t.Fatalf("resume loss was flattened: %v", err)
	}
	if calls.Load() != 1 || store.saves.Load() != 1 || store.deleteCount != 0 || store.count() != 1 || len(backend.completeCalls) != 0 || len(backend.failCalls) != 0 || len(backend.escalateCalls) != 0 {
		t.Fatalf("resume wrote after loss: gates=%d saves=%d deletes=%d complete=%d fail=%d escalate=%d", calls.Load(), store.saves.Load(), store.deleteCount, len(backend.completeCalls), len(backend.failCalls), len(backend.escalateCalls))
	}
}
