//go:build unix

package worker

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/testutil/workspacerecordfake"
)

type resultFrontierBeginner interface {
	beginResultReconciliation(context.Context, *executor.Workspace, executor.LeaseRef) (func() error, error)
}

func resultAuthority(t *testing.T, f *trustWorkspace) (*LeaseHandle, *renewalController, *initialRenewalClock) {
	t.Helper()
	return buildResultAuthority(t, f, nil)
}

func buildResultAuthority(t *testing.T, f *trustWorkspace, install func(*leaseRenewalObserver)) (*LeaseHandle, *renewalController, *initialRenewalClock) {
	t.Helper()
	ref := executor.LeaseRef{Token: f.lease.LeaseToken, Generation: f.lease.LeaseGeneration}
	h := newLeaseHandle(t.Context(), executor.LeaseBinding{Run: f.lease.Run, ExecutionID: "result-execution", TaskID: f.lease.TaskID, Lease: ref}, nil, nil)
	clock := &initialRenewalClock{}
	clock.nanos.Store(time.Date(2040, 1, 2, 3, 4, 5, 0, time.UTC).UnixNano())
	c := newRenewalController(h, renewalFunc(func(_ context.Context, ref executor.LeaseRef) (LeaseRenewal, error) {
		now := clock.now()
		return LeaseRenewal{Lease: ref, ServerTime: now, ExpiresAt: now.Add(time.Minute)}, nil
	}), time.Second)
	c.now = clock.now
	c.schedule = func(time.Duration, func()) renewalTimer { return renewalManualTimer{} }
	observer := newLeaseRenewalObserver()
	if install != nil {
		install(observer)
	}
	c.observer = observer
	h.renewal = c
	t.Cleanup(func() { c.stop(); h.Retire() })
	if err := c.admit(time.Minute, false); err != nil {
		t.Fatal(err)
	}
	return h, c, clock
}
func TestWorkspaceResultReadinessFixedFrontierUnderContinuousRenewal(t *testing.T) {
	f := newTrustWorkspace(t, true)
	h, c, clock := resultAuthority(t, f)
	initial, failed, parked, release := make(chan struct{}), make(chan error, 1), make(chan struct{}), make(chan struct{})
	var released atomic.Bool
	unblock := func() {
		if released.CompareAndSwap(false, true) {
			close(release)
		}
	}
	defer unblock()
	var calls atomic.Int32
	provider := workspacerecordfake.New(f.provider, func(executor.LeaseRef) workspacerecordfake.Hooks {
		return workspacerecordfake.Hooks{Before: func(call workspacerecordfake.Call) context.Context {
			if call.Ordinal == 2 {
				ctx, cancel := context.WithDeadline(call.Context, time.Unix(1, 0))
				cancel()
				return ctx
			}
			if call.Ordinal == 3 {
				close(parked)
				<-release
			}
			return nil
		}, After: func(call workspacerecordfake.Call, err error) {
			if call.Ordinal == 1 {
				close(initial)
				return
			}
			if call.Ordinal == 2 {
				failed <- err
				return
			}
			if calls.Add(1) > 3 {
				t.Error("fixed-frontier callback bound exceeded by moving authority head")
				return
			}
			if err != nil {
				t.Errorf("healthy callback failed: %v", err)
				return
			}
			clock.advance(time.Second)
			if err := c.renew(false, false); err != nil {
				t.Errorf("authority renewal failed: %v", err)
			}
		}}
	})
	scoped, p := scopeRunWorkspace(provider, h)
	defer func() { unblock(); _ = p.closeObservation() }()
	ws, err := scoped.Provision(h.Context(), executor.ProvisionOptsFromLease(*f.lease))
	if err != nil {
		t.Fatal(err)
	}
	waitIsolationSignal(t, initial, "initial record not joined")
	clock.advance(time.Second)
	if err := c.renew(false, false); err != nil {
		t.Fatal(err)
	}
	if err := <-failed; !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	if !executor.WorktreeRecordActivityStale(ws.RootDir) {
		t.Fatal("failure did not latch")
	}
	clock.advance(time.Second)
	if err := c.renew(false, false); err != nil {
		t.Fatal(err)
	}
	waitIsolationSignal(t, parked, "prior healthy writer did not enter")
	clock.advance(time.Second)
	if err := c.renew(false, false); err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	frontier := c.epoch
	c.mu.Unlock()
	begin, ok := any(p).(resultFrontierBeginner)
	if !ok {
		t.Fatal("missing fixed-frontier result readiness coordination")
	}
	join, err := begin.beginResultReconciliation(h.Context(), ws, h.binding.Lease)
	if err != nil {
		t.Fatal(err)
	}
	unblock()
	if err := join(); err != nil {
		t.Fatal(err)
	}
	_, stale, accepted, persisted, _, state := c.observer.status(h.binding.Lease)
	if stale || state != "recorded" || persisted != frontier || accepted <= frontier || calls.Load() > 3 {
		t.Fatalf("frontier did not settle: F=%d accepted=%d persisted=%d stale=%v state=%s calls=%d", frontier, accepted, persisted, stale, state, calls.Load())
	}
	if _, err := executor.CaptureWorkspaceResult(h.Context(), ws, h.binding.Lease); err != nil {
		t.Fatal(err)
	}
	if maximum := p.provider.(*workspacerecordfake.Provider).MaximumConcurrent(); maximum != 1 {
		t.Fatalf("overlapping physical writers: %d", maximum)
	}
	before := calls.Load()
	clock.advance(time.Second)
	if err := c.renew(false, false); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != before {
		t.Fatal("renewal after cutoff invoked recorder")
	}
	if err := h.Check(); err != nil {
		t.Fatal(err)
	}
	backend := &trustBackend{}
	result, err := executor.CaptureWorkspaceResult(h.Context(), ws, h.binding.Lease)
	if err != nil {
		t.Fatal(err)
	}
	finalizer := executor.NewRunFinalizer(h.Context(), executor.RunFinalizerConfig{Lease: *f.lease, Source: guardTaskSource(backend, h), Admission: h, Provisioner: scoped})
	finalizer.SetWorkspace(ws)
	if err := finalizer.Finalize(h.Context(), executor.Finalization{Payload: executor.TerminalPayload{Kind: executor.TerminalReportComplete, Result: executor.RunResult{Success: true, WorkspaceResultRef: result}}}); err != nil {
		t.Fatal(err)
	}
	if len(backend.results) != 1 || backend.results[0].WorkspaceResultRef == nil || len(backend.reasons) != 0 {
		t.Fatal("frontier did not deliver one named Complete")
	}

}
