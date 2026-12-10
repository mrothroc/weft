package worker

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

type deliveryRenewalBackend struct {
	*deliveryBackend
	rolling        chan struct{}
	rollingRelease chan struct{}
	calls          atomic.Int32
	cadence        time.Duration
}

func (b *deliveryRenewalBackend) Register(context.Context, WorkerIdentity) (RegisterResponse, error) {
	cadence := b.cadence
	if cadence == 0 {
		cadence = 20 * time.Second
	}
	return RegisterResponse{Accepted: true, HeartbeatInterval: cadence}, nil
}
func (b *deliveryRenewalBackend) RenewLease(ctx context.Context, ref executor.LeaseRef) (LeaseRenewal, error) {
	if b.calls.Add(1) == 2 {
		close(b.rolling)
		<-b.rollingRelease
	}
	now := time.Now()
	return LeaseRenewal{Lease: ref, ServerTime: now, ExpiresAt: now.Add(time.Minute)}, nil
}
func TestTerminalJoinDeadlinePersistsInRunLedger(t *testing.T) {
	lease := terminalLease()
	lease.Workflow = nil
	lease.TaskID = "join-ledger-task"
	lease.ExecutionID = "join-ledger-run"
	lease.Contract.ExecutionTimeout = 0
	b := &deliveryRenewalBackend{deliveryBackend: &deliveryBackend{lease: lease, entered: make(chan context.Context, 1), release: make(chan struct{}), closed: make(chan struct{})}, rolling: make(chan struct{}), rollingRelease: make(chan struct{})}
	engineEntered, engineRelease := make(chan struct{}), make(chan struct{})
	w := NewWorkerLoop(b, b, b, func(string) (executor.RuntimeEngine, error) {
		return workerRuntimeEngineFunc(func(ctx context.Context, _ executor.TaskLease, _ *executor.Workspace) (gate.StageOutput, error) {
			close(engineEntered)
			select {
			case <-engineRelease:
			case <-ctx.Done():
				return gate.StageOutput{}, ctx.Err()
			}
			return gate.StageOutput{}, nil
		}), nil
	}, &wfMockProvisioner{rootDir: t.TempDir()}, workerAcceptingGateRunner{}, WorkerIdentity{}, 1, time.Millisecond, time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	defer b.unblock()
	defer close(b.rollingRelease)
	done := make(chan error, 1)
	go func() { done <- w.Run(ctx) }()
	select {
	case <-engineEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("engine not entered")
	}
	handles := w.snapshotHandles()
	if len(handles) != 1 {
		t.Fatal("captured acquisition absent")
	}
	h := handles[0]
	renewalDone := make(chan error, 1)
	go func() { renewalDone <- h.renewal.renew(false, false) }()
	<-b.rolling
	// Model a local campaign that cannot publish completion, independently of RPC cancellation.
	joinBlocked := make(chan struct{})
	defer close(joinBlocked)
	joinStarted := make(chan struct{}, 1)
	deadlineSignal := make(chan time.Time, 1)
	h.mu.Lock()
	h.attemptDone = joinBlocked
	h.joinStarted = joinStarted
	h.joinDeadlineSignal = deadlineSignal
	h.mu.Unlock()
	close(engineRelease)
	waitRenewalSignal(t, joinStarted, "terminal reservation not reached")
	cancel()
	deadlineSignal <- time.Now()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), lease.TaskID) {
			t.Errorf("join ledger must retain undelivered task after retirement: %v", err)
		}
	case <-time.After(6 * time.Second):
		t.Error("join ledger Run exceeded drain budget")
	}
	if b.reports.Load() != 0 {
		t.Errorf("join deadline allowed terminal provider entry: %d", b.reports.Load())
	}
	if h.LossError() != nil {
		t.Errorf("healthy join deadline recorded lease loss: %v", h.LossError())
	}
	select {
	case <-renewalDone:
	case <-time.After(time.Second):
		t.Error("retirement did not stop controller attempt")
	}
}

func TestTerminalJoinRespectsControllerDeadline(t *testing.T) {
	h := newLeaseHandle(context.Background(), lossTestBinding(), nil, nil)
	defer h.Retire()
	entered, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	c := newRenewalController(h, renewalFunc(func(_ context.Context, ref executor.LeaseRef) (LeaseRenewal, error) {
		close(entered)
		<-release
		now := time.Now()
		return LeaseRenewal{Lease: ref, ServerTime: now, ExpiresAt: now.Add(time.Minute)}, nil
	}), 80*time.Millisecond)
	c.validity = time.Minute
	c.deadline = time.Now().Add(time.Minute)
	h.renewal = c
	defer c.stop()
	renewed := make(chan error, 1)
	go func() { renewed <- c.renew(false, false) }()
	<-entered
	backend := &guardTestSource{t: t}
	source := guardTaskSource(backend, h)
	terminal := make(chan error, 1)
	go func() { terminal <- source.Complete(h.Context(), h.Binding().Lease.Token, executor.RunResult{}) }()
	select {
	case err := <-terminal:
		if err != nil || backend.calls.Load() != 1 || h.LossError() != nil {
			t.Errorf("settlement withheld report while confirmed authority remained: %v calls=%d loss=%v", err, backend.calls.Load(), h.LossError())
		}
	case <-time.After(time.Second):
		t.Error("terminal join waited for context-ignoring renewal provider")
	}
	select {
	case <-renewed:
	case <-time.After(time.Second):
		t.Error("settlement did not abandon the pending local attempt")
	}
}

func TestTerminalJoinExpiryRevokesImmediately(t *testing.T) {
	released := make(chan struct{})
	h := newLeaseHandle(context.Background(), lossTestBinding(), func() { close(released) }, nil)
	defer h.Retire()
	var clock atomic.Int64
	clock.Store(time.Date(2040, 1, 1, 0, 0, 0, 0, time.UTC).UnixNano())
	var calls atomic.Int32
	entered, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	c := newRenewalController(h, renewalFunc(func(_ context.Context, ref executor.LeaseRef) (LeaseRenewal, error) {
		if calls.Add(1) == 2 {
			close(entered)
			<-release
		}
		now := time.Unix(0, clock.Load())
		return LeaseRenewal{Lease: ref, ServerTime: now, ExpiresAt: now.Add(time.Second)}, nil
	}), time.Second)
	h.renewal = c
	defer c.stop()
	c.now = func() time.Time { return time.Unix(0, clock.Load()) }
	var expire func()
	c.schedule = func(_ time.Duration, f func()) renewalTimer { expire = f; return renewalManualTimer{} }
	if err := c.admit(time.Second, false); err != nil {
		t.Fatal(err)
	}
	renewed := make(chan error, 1)
	go func() { renewed <- c.renew(false, false) }()
	<-entered
	source := newSettlementControlSource(h)
	defer source.unblock()
	terminal := make(chan error, 1)
	go func() {
		terminal <- guardTaskSource(source, h).Complete(h.Context(), h.Binding().Lease.Token, executor.RunResult{})
	}()
	waitRenewalSignal(t, source.entered, "terminal mutation barrier not reached")
	c.mu.Lock()
	deadline := c.deadline
	c.mu.Unlock()
	clock.Store(deadline.UnixNano())
	expire()
	select {
	case <-h.Context().Done():
	case <-time.After(time.Second):
		t.Error("confirmed expiry waited for renewal join")
	}
	select {
	case <-released:
	default:
		t.Error("confirmed join expiry withheld permit")
	}
	source.unblock()
	select {
	case err := <-terminal:
		if !errors.Is(err, executor.ErrLeaseLost) || source.calls.Load() != 0 {
			t.Errorf("join expiry allowed terminal mutation: %v calls=%d", err, source.calls.Load())
		}
	case <-time.After(time.Second):
		t.Error("join expiry did not finish terminal admission")
	}
	select {
	case <-renewed:
	case <-time.After(time.Second):
		t.Error("join expiry did not cancel controller")
	}
}
