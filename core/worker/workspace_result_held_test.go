//go:build unix

package worker

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
)

// The shared mutex models provider serialization, including a failure published
// before callback return. Count disposition entry before that uncancellable lock.
type resultHeldState struct {
	mu                                      sync.Mutex
	initial, entered, fail, failed, release chan struct{}
	once                                    sync.Once
	writes, dispositions                    atomic.Int32
	recordCalls                             atomic.Int32
	rawEntry                                chan struct{}
}

func newResultHeldState(t *testing.T) *resultHeldState {
	s := &resultHeldState{initial: make(chan struct{}), entered: make(chan struct{}), fail: make(chan struct{}), failed: make(chan struct{}), release: make(chan struct{}), rawEntry: make(chan struct{}, 1)}
	t.Cleanup(s.unblock)
	return s
}
func (s *resultHeldState) unblock() { s.once.Do(func() { close(s.release) }) }

type resultHeldProvider struct {
	executor.LeaseWorkspaceProvisioner
	state *resultHeldState
}

func (p *resultHeldProvider) ScopeManagedLease(ref executor.LeaseRef, cadence time.Duration, at time.Time) (executor.LeaseWorkspaceProvisioner, error) {
	scoped, err := p.LeaseWorkspaceProvisioner.ScopeManagedLease(ref, cadence, at)
	if err != nil {
		return nil, err
	}
	return &resultHeldProvider{scoped, p.state}, nil
}
func (p *resultHeldProvider) RecordWorkspaceRenewal(ctx context.Context, ws *executor.Workspace, ref executor.LeaseRef, at time.Time) error {
	s := p.state
	s.recordCalls.Add(1)
	s.mu.Lock()
	defer s.mu.Unlock()
	ordinal := s.writes.Add(1)
	if ordinal != 2 {
		err := p.LeaseWorkspaceProvisioner.RecordWorkspaceRenewal(ctx, ws, ref, at)
		if ordinal == 1 {
			close(s.initial)
		}
		return err
	}
	close(s.entered)
	select {
	case <-s.fail:
		expired, cancel := context.WithDeadline(ctx, time.Unix(1, 0))
		cancel()
		err := p.LeaseWorkspaceProvisioner.RecordWorkspaceRenewal(expired, ws, ref, at)
		close(s.failed)
		<-s.release
		return err
	case <-s.release:
		return p.LeaseWorkspaceProvisioner.RecordWorkspaceRenewal(context.WithoutCancel(ctx), ws, ref, at)
	}
}
func (p *resultHeldProvider) RecordWorkspaceDisposition(ctx context.Context, ws *executor.Workspace, value string) error {
	p.state.dispositions.Add(1)
	select {
	case p.state.rawEntry <- struct{}{}:
	default:
	}
	p.state.mu.Lock()
	defer p.state.mu.Unlock()
	return p.LeaseWorkspaceProvisioner.RecordWorkspaceDisposition(ctx, ws, value)
}

// This real-time watchdog names missing fixture barriers. The asserted property
// is the event order and refusal while the writer still owns serialization.
const resultHangWatchdog = 60 * time.Second

func waitResultSignal(t *testing.T, signal <-chan struct{}, barrier string) {
	t.Helper()
	watchdog := time.NewTimer(resultHangWatchdog)
	defer watchdog.Stop()
	select {
	case <-signal:
	case <-watchdog.C:
		t.Fatalf("hang watchdog: %s barrier", barrier)
	}
}

func resultPark(t *testing.T, c *renewalController, clock *initialRenewalClock, s *resultHeldState) {
	t.Helper()
	waitResultSignal(t, s.initial, "initial recorder write")
	clock.advance(time.Second)
	if err := c.renew(false, false); err != nil {
		t.Fatal(err)
	}
	waitResultSignal(t, s.entered, "parked recorder entry")
}
func resultAwaitReady(t *testing.T, join func() error, s *resultHeldState) {
	t.Helper()
	done := make(chan error, 1)
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		done <- join()
	}()
	watchdog := time.NewTimer(resultHangWatchdog)
	defer watchdog.Stop()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
		select {
		case <-s.release:
			t.Fatal("healthy readiness returned after writer release")
		default:
		}
	case <-watchdog.C:
		t.Error("hang watchdog: healthy readiness return barrier")
		s.unblock()
		waitResultSignal(t, exited, "readiness join exit after recorder release")
		t.FailNow()
	}
}
func TestWorkspaceResultHealthyCutoffDoesNotJoinRecorder(t *testing.T) {
	f := newTrustWorkspace(t, true)
	h, c, clock := resultAuthority(t, f)
	s := newResultHeldState(t)
	scoped, p := scopeRunWorkspace(&resultHeldProvider{f.provider, s}, h)
	defer func() { resultCloseHeld(p, s) }()
	ws, err := scoped.Provision(h.Context(), executor.ProvisionOptsFromLease(*f.lease))
	if err != nil {
		t.Fatal(err)
	}
	resultPark(t, c, clock, s)
	clock.advance(time.Second)
	if err := c.renew(false, false); err != nil {
		t.Fatal(err)
	}
	join, err := p.beginResultReconciliation(h.Context(), ws, h.binding.Lease)
	if err != nil {
		t.Fatal(err)
	}
	resultAwaitReady(t, join, s)
	if executor.WorktreeRecordActivityStale(ws.RootDir) {
		t.Fatal("healthy readiness manufactured a hold")
	}
	if _, err := executor.CaptureWorkspaceResult(h.Context(), ws, h.binding.Lease); err != nil {
		t.Fatal(err)
	}
	clock.advance(time.Second)
	if err := c.renew(false, false); err != nil {
		t.Fatal(err)
	}
	s.unblock()
	if err := p.closeObservation(); err != nil {
		t.Fatal(err)
	}
	if s.writes.Load() != 2 {
		t.Fatal("post-cutoff renewal invoked recorder")
	}
}
func TestWorkspaceResultMarkerBeforeObserverFailureTriggersRepair(t *testing.T) {
	f := newTrustWorkspace(t, true)
	h, c, clock := resultAuthority(t, f)
	s := newResultHeldState(t)
	scoped, p := scopeRunWorkspace(&resultHeldProvider{f.provider, s}, h)
	defer func() { resultCloseHeld(p, s) }()
	ws, err := scoped.Provision(h.Context(), executor.ProvisionOptsFromLease(*f.lease))
	if err != nil {
		t.Fatal(err)
	}
	resultPark(t, c, clock, s)
	close(s.fail)
	<-s.failed
	if !executor.WorktreeRecordActivityStale(ws.RootDir) {
		t.Fatal("real failure did not publish stale")
	}
	c.observer.mu.Lock()
	lastErr := c.observer.subscriptions[h.binding.Lease].err
	c.observer.mu.Unlock()
	if lastErr != nil {
		t.Fatal("failure metadata preceded held callback return")
	}
	join, err := p.beginResultReconciliation(h.Context(), ws, h.binding.Lease)
	if err != nil {
		t.Fatal(err)
	}
	s.unblock()
	// Subsequent checked replay uses the real provider without the test barrier.
	// The wrapper only parks its second write.
	if err := join(); err != nil {
		t.Fatal(err)
	}
	if executor.WorktreeRecordActivityStale(ws.RootDir) {
		t.Fatal("repair did not clear activity latch")
	}
}
func TestWorkspaceResultHealthyReadinessDoesNotAuthorizeCleanup(t *testing.T) {
	f := newTrustWorkspace(t, true)
	h, c, clock := resultAuthority(t, f)
	s := newResultHeldState(t)
	scoped, p := scopeRunWorkspace(&resultHeldProvider{f.provider, s}, h)
	ws, err := scoped.Provision(h.Context(), executor.ProvisionOptsFromLease(*f.lease))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { resultCloseHeld(p, s) }()
	resultPark(t, c, clock, s)
	join, err := p.beginResultReconciliation(h.Context(), ws, h.binding.Lease)
	if err != nil {
		t.Fatal(err)
	}
	resultAwaitReady(t, join, s)
	if err := p.Cleanup(h.Context(), ws); err == nil {
		t.Fatal("healthy readiness authorized unjoined cleanup")
	}
	if !executor.WorktreeRecordActivityStale(ws.RootDir) {
		t.Fatal("failed drain has no hold")
	}
	if s.dispositions.Load() != 0 {
		t.Fatal("unjoined writer reached provider")
	}
	s.unblock()
	c.observer.mu.Lock()
	done := c.observer.subscriptions[h.binding.Lease].done
	c.observer.mu.Unlock()
	<-done
	if err := p.Cleanup(h.Context(), ws); err == nil {
		t.Fatal("late join authorized cleanup")
	}
	if _, err := os.Stat(ws.RootDir); err != nil {
		t.Fatal(err)
	}
	if err := executor.NotifyWorkspaceDisposition(h.Context(), scoped, ws, executor.WorktreeRecoveryUnsettled); err == nil {
		t.Fatal("cached failure allowed preservation")
	}
}
func resultCheckRetained(t *testing.T, ws *executor.Workspace, s *resultHeldState) {
	t.Helper()
	if s.dispositions.Load() != 0 {
		t.Fatal("raw preservation entered while writer owned serialization")
	}
	if _, err := os.Stat(ws.RootDir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(ws.RootDir), "activity-stale.json")); err != nil {
		t.Fatal(err)
	}
	if !executor.WorktreeRecordActivityStale(ws.RootDir) {
		t.Fatal("unjoined writer lost hold")
	}
}

// A failed close is cached, so fixture teardown must separately join actual I/O.
func resultCloseHeld(p *leaseWorkspaceProvisioner, s *resultHeldState) {
	s.unblock()
	_ = p.closeObservation()
	if joined := resultSubscriptionDone(p); joined != nil {
		<-joined
	}
}

func resultSubscriptionDone(p *leaseWorkspaceProvisioner) <-chan struct{} {
	p.observer.mu.Lock()
	defer p.observer.mu.Unlock()
	if sub := p.observer.subscriptions[p.handle.binding.Lease]; sub != nil {
		return sub.done
	}
	return nil
}

func TestWorkspaceResultCanceledCutoffResolvesDecision(t *testing.T) {
	f := newTrustWorkspace(t, true)
	h, _, _ := resultAuthority(t, f)
	s := newResultHeldState(t)
	scoped, p := scopeRunWorkspace(&resultHeldProvider{f.provider, s}, h)
	defer resultCloseHeld(p, s)
	ws, err := scoped.Provision(h.Context(), executor.ProvisionOptsFromLease(*f.lease))
	if err != nil {
		t.Fatal(err)
	}
	<-s.initial
	ctx, cancel := context.WithCancel(h.Context())
	defer cancel()
	if _, err := p.captureResultReconciliation(ctx, ws, h.binding.Lease); err != nil {
		t.Fatal(err)
	}
	cancel()
	join, err := p.beginResultReconciliation(ctx, ws, h.binding.Lease)
	if err != nil {
		t.Fatal(err)
	}
	if err := join(); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled cutoff lost cause: %v", err)
	}
	waitResultSignal(t, resultSubscriptionDone(p), "canceled cutoff consumer exit")
	if s.writes.Load() != 1 {
		t.Fatal("canceled decision admitted a physical repair")
	}
	if err := p.RecordWorkspaceDisposition(h.Context(), ws, executor.WorktreeRecoveryUnsettled); err == nil {
		t.Fatal("canceled readiness failure was not cached")
	}
	if s.dispositions.Load() != 0 {
		t.Fatal("canceled cutoff reached raw disposition")
	}
}
