package worker

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

type resumeProgressStore struct {
	*resumeMockCheckpointStore
	calls int
	ctx   context.Context
	saved executor.GateCheckpoint
	err   error
}

func (s *resumeProgressStore) SaveCheckpoint(ctx context.Context, cp executor.GateCheckpoint) error {
	s.calls++
	s.ctx, s.saved = ctx, cp
	if s.err != nil {
		return s.err
	}
	return s.resumeMockCheckpointStore.SaveCheckpoint(ctx, cp)
}

func TestSaveResumeProgressMeteringAndOriginalContext(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", t.TempDir())
	for _, arm := range []string{"healthy", "save-error", "nil-store"} {
		t.Run(arm, func(t *testing.T) {
			cp := validCheckpoint(t)
			cp.WorkspaceURI, cp.RetryCount = "store://workspace", 3
			original := cp
			store := &resumeProgressStore{resumeMockCheckpointStore: newResumeMockCheckpointStore()}
			if arm == "save-error" {
				store.err = errors.New("save unavailable")
			}
			loop := newWorkerLoopForResume(&resumeMockBackend{}, nil, store)
			if arm == "nil-store" {
				loop.SetCheckpointStore(nil)
			}
			type markerKey struct{}
			ctx, cancel := context.WithTimeout(context.WithValue(context.Background(), markerKey{}, "original"), time.Minute)
			defer cancel()
			passed := []gate.GateResult{{GateName: "accepted", Passed: true}}
			before := executor.GlobalCheckpointMetrics.SaveTotal.Load()
			loop.saveResumeProgress(ctx, &cp, passed, nil)
			wantMetric := int64(0)
			if arm == "healthy" {
				wantMetric = 1
			}
			if delta := executor.GlobalCheckpointMetrics.SaveTotal.Load() - before; delta != wantMetric {
				t.Errorf("SaveTotal delta = %d, want %d", delta, wantMetric)
			}
			if !reflect.DeepEqual(cp, original) {
				t.Error("resume save mutated original checkpoint")
			}
			if arm == "nil-store" {
				if store.calls != 0 {
					t.Error("nil store entered save")
				}
				return
			}
			if store.calls != 1 || store.ctx != ctx {
				t.Errorf("save calls = %d; original context forwarded = %t", store.calls, store.ctx == ctx)
			}
			want := original
			want.PassedGates = passed
			want.CommandID = store.saved.CommandID
			if !reflect.DeepEqual(store.saved, want) {
				t.Errorf("saved checkpoint = %#v, want %#v", store.saved, want)
			}
			passed[0].GateName = "changed-after-save"
			if store.saved.PassedGates[0].GateName != "accepted" {
				t.Error("saved PassedGates aliases caller slice")
			}
		})
	}
}

// A resume re-save changes the stored checkpoint, so it is a new command.
// Resending the loaded command id with different content is refused by a
// verifying store as a command conflict, which silently lost every resume
// progress save.
func TestSaveResumeProgressIssuesFreshCommand(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", t.TempDir())
	cp := validCheckpoint(t)
	store := &resumeProgressStore{resumeMockCheckpointStore: newResumeMockCheckpointStore()}
	loop := newWorkerLoopForResume(&resumeMockBackend{}, nil, store)
	loop.saveResumeProgress(context.Background(), &cp, []gate.GateResult{{GateName: "accepted", Passed: true}}, nil)
	first := store.saved.CommandID
	if store.calls != 1 || first == "" || first == cp.CommandID {
		t.Fatalf("resume save sent command %q for loaded command %q (calls=%d)", first, cp.CommandID, store.calls)
	}
	loop.saveResumeProgress(context.Background(), &cp, []gate.GateResult{{GateName: "accepted", Passed: true}, {GateName: "next", Passed: true}}, nil)
	if store.saved.CommandID == first || store.saved.CommandID == cp.CommandID {
		t.Fatalf("second resume save reused command %q", store.saved.CommandID)
	}
}

func TestSaveResumeProgressSkipsLeaseLoss(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", t.TempDir())
	for _, arm := range []string{"guard-value", "cancel-cause"} {
		t.Run(arm, func(t *testing.T) {
			cp := validCheckpoint(t)
			store := &resumeProgressStore{resumeMockCheckpointStore: newResumeMockCheckpointStore()}
			store.add(cp)
			loop := newWorkerLoopForResume(&resumeMockBackend{}, nil, store)
			lost := &executor.LeaseLostError{Loss: executor.LeaseLoss{Reason: executor.LeaseLossExpired}}
			ctx := context.Background()
			if arm == "guard-value" {
				ctx = executor.WithLeaseLossGuard(ctx, cleanupLossGuard{lost})
			} else {
				var cancel context.CancelCauseFunc
				ctx, cancel = context.WithCancelCause(ctx)
				cancel(lost)
			}
			before := executor.GlobalCheckpointMetrics.SaveTotal.Load()
			loop.saveResumeProgress(ctx, &cp, []gate.GateResult{{GateName: "after-loss", Passed: true}}, nil)
			stored, err := store.LoadCheckpoint(context.Background(), cp.TaskID)
			if err != nil {
				t.Fatal(err)
			}
			if store.calls != 0 || !reflect.DeepEqual(*stored, cp) {
				t.Errorf("lease loss entered save or changed checkpoint: calls=%d", store.calls)
			}
			if delta := executor.GlobalCheckpointMetrics.SaveTotal.Load() - before; delta != 0 {
				t.Errorf("lost save incremented SaveTotal by %d", delta)
			}
		})
	}
}

func TestResumeProgressSaveFailureIsBestEffort(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", t.TempDir())
	for _, failing := range []bool{false, true} {
		name := "healthy"
		if failing {
			name = "save-error"
		}
		t.Run(name, func(t *testing.T) {
			cp := validCheckpoint(t)
			store := &resumeProgressStore{resumeMockCheckpointStore: newResumeMockCheckpointStore()}
			store.add(cp)
			if failing {
				store.err = errors.New("save unavailable")
			}
			backend := &resumeMockBackend{}
			gates := &resumeCaptureGateRunner{fn: func(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
				return approveResult(names[0]), nil
			}}
			loop := newWorkerLoopForResume(backend, gates, store)
			before := executor.GlobalCheckpointMetrics.SaveTotal.Load()
			if err := loop.processCheckpoint(context.Background(), &cp); err != nil {
				t.Fatal(err)
			}
			if store.calls != 2 || len(backend.completeCalls) != 1 || store.count() != 0 {
				t.Errorf("resume did not complete: saves=%d completes=%d rows=%d", store.calls, len(backend.completeCalls), store.count())
			}
			want := int64(2)
			if failing {
				want = 0
			}
			if delta := executor.GlobalCheckpointMetrics.SaveTotal.Load() - before; delta != want {
				t.Errorf("SaveTotal delta = %d, want %d", delta, want)
			}
		})
	}
}
