package executor

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/gate"
)

// reviewAdmission both admits terminal outcomes and supplies the same owner the
// lease acquisition bound.
type reviewAdmission struct{ latch *TerminalOutcomeLatch }

func (reviewAdmission) Prepare(context.Context, PreparedOutcome, time.Time) (TerminalDelivery, error) {
	return nil, errors.New("review admission does not deliver")
}
func (a reviewAdmission) TerminalOutcomeLatch() *TerminalOutcomeLatch { return a.latch }

// TestReviewFinalizerFallbackBindingCarriesRun proves a finalizer built without
// a context LeaseBinding still matches an admission-supplied latch bound to the
// lease's full run binding.
func TestReviewFinalizerFallbackBindingCarriesRun(t *testing.T) {
	lease := newTestLease()
	lease.Run = RunBinding{
		RunID:        "run-review",
		Attempt:      2,
		DispatchedAt: time.Now().UTC(),
		Placement:    "local",
		Lease:        LeaseRef{Token: lease.LeaseToken, Generation: lease.LeaseGeneration},
	}
	latch := NewTerminalOutcomeLatch(LeaseBinding{Run: lease.Run, ExecutionID: lease.ExecutionID, TaskID: lease.TaskID, Lease: LeaseRef{Token: lease.LeaseToken, Generation: lease.LeaseGeneration}})
	f := NewRunFinalizer(context.Background(), RunFinalizerConfig{Lease: lease, Admission: reviewAdmission{latch: latch}})
	if err := f.Check(context.Background(), nil); err != nil {
		t.Fatalf("fallback binding lost the run identity: %v", err)
	}
	if got := f.TerminalOutcomeLatch(); got != latch {
		t.Fatalf("finalizer did not adopt the admission latch: %p != %p", got, latch)
	}
}

// TestReviewResolveRunOutcomeKeepsWorkspaceRecovery proves a workspace capture
// recovery keeps its classification over a recorded lease loss.
func TestReviewResolveRunOutcomeKeepsWorkspaceRecovery(t *testing.T) {
	latch := NewTerminalOutcomeLatch(LeaseBinding{TaskID: "task-42"})
	if !latch.ObserveLoss(&LeaseLostError{Loss: LeaseLoss{Reason: LeaseLossExpired}}, false) {
		t.Fatal("control: latch refused to record the loss")
	}
	if latch.LossError() == nil {
		t.Fatal("control: latch recorded no loss")
	}
	ctx := WithTerminalOutcomeLatch(context.Background(), latch)
	cause := &WorkspaceResultRecoveryError{RootDir: "/r", Err: errors.New("x")}
	var recovery *WorkspaceResultRecoveryError
	if got := ResolveRunOutcome(ctx, cause); !errors.As(got, &recovery) {
		t.Fatalf("workspace recovery yielded to the loss: %T: %v", got, got)
	}
	plain := errors.New("plain")
	if got := ResolveRunOutcome(ctx, plain); !errors.Is(got, ErrLeaseLost) {
		t.Fatalf("control: a plain cause must still resolve to the loss, got %T: %v", got, got)
	}
}

// TestReviewFinishRunKeepsWorkspaceRecoveryOverLoss proves finalization keeps
// the typed capture recovery and neither reports nor destroys the workspace.
func TestReviewFinishRunKeepsWorkspaceRecoveryOverLoss(t *testing.T) {
	ctx := WithLeaseLossGuard(context.Background(), capturedLossGuard{&LeaseLostError{Loss: LeaseLoss{Reason: LeaseLossExpired}}})
	prov := &reportTestProvisioner{root: t.TempDir()}
	source := &reportTestSource{}
	f := NewRunFinalizer(ctx, RunFinalizerConfig{Lease: newTestLease(), Source: source, Provisioner: prov})
	f.SetWorkspace(&Workspace{RootDir: prov.root})
	cause := &WorkspaceResultRecoveryError{RootDir: prov.root, Err: errors.New("capture")}
	err := f.FinishRun(ctx, cause)
	var recovery *WorkspaceResultRecoveryError
	if !errors.As(err, &recovery) || len(source.calls) != 0 || prov.cleaned {
		t.Fatalf("workspace recovery lost at finish: err=%v reports=%v cleanup=%v", err, source.calls, prov.cleaned)
	}
}

// TestReviewRuntimeGateWorkspaceRecoveryPrecedesLoss proves a gate-time capture
// recovery survives a concurrent loss without terminal reports or cleanup.
func TestReviewRuntimeGateWorkspaceRecoveryPrecedesLoss(t *testing.T) {
	var loss atomic.Pointer[LeaseLostError]
	ctx := WithLeaseLossGuard(context.Background(), lossAuditGuard{check: func() error {
		if lost := loss.Load(); lost != nil {
			return lost
		}
		return nil
	}})
	source := &reportTestSource{}
	prov := &reportTestProvisioner{root: t.TempDir()}
	gates := lossAuditGate{run: func(context.Context) (*gate.RunResult, error) {
		loss.Store(&LeaseLostError{Loss: LeaseLoss{Reason: LeaseLossExpired}})
		return nil, &WorkspaceResultRecoveryError{RootDir: "/r", Err: errors.New("capture")}
	}}
	rt := NewRunnerRuntime(newTestLease(), prov, &stubEngine{}, gates, source)
	store := newMockCheckpointStore()
	rt.SetCheckpointStore(store)
	var recovery *WorkspaceResultRecoveryError
	err := rt.Run(ctx)
	if !errors.As(err, &recovery) || len(source.calls) != 0 || store.deleteCount != 0 || prov.cleaned {
		t.Fatalf("gate capture recovery yielded to loss: err=%v reports=%v deletes=%d cleanup=%v", err, source.calls, store.deleteCount, prov.cleaned)
	}
}
