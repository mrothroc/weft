package worker

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
)

// renewalIsolationAuthority exposes the actual RPC context so the test waits
// for its real completion/deadline, rather than guessing observer wall time.
type renewalIsolationAuthority struct {
	calls    atomic.Int32
	contexts chan context.Context
	base     time.Time
}

func (*renewalIsolationAuthority) LeaseTask(context.Context) (*executor.TaskLease, error) {
	return nil, executor.ErrNoTasks
}
func (r *renewalIsolationAuthority) RenewLease(ctx context.Context, ref executor.LeaseRef) (LeaseRenewal, error) {
	n := r.calls.Add(1)
	r.contexts <- ctx
	anchor := r.base.Add(time.Duration(n) * time.Millisecond)
	return LeaseRenewal{Lease: ref, ServerTime: anchor, ExpiresAt: anchor.Add(10 * time.Second)}, nil
}
func newIsolationGrant(t *testing.T, cadence time.Duration, pool bool) (*LeaseHandle, *renewalIsolationAuthority) {
	t.Helper()
	ref := executor.LeaseRef{Token: "isolated-renewal", Generation: "1"}
	h := newLeaseHandle(t.Context(), executor.LeaseBinding{Run: fixtureRun(ref.Token, ref.Generation), ExecutionID: "isolation-execution", TaskID: "isolation-subject", Lease: ref}, nil, nil)
	t.Cleanup(h.Retire)
	r := &renewalIsolationAuthority{contexts: make(chan context.Context, 16), base: time.Now().UTC()}
	var err error
	if pool {
		w := NewWorkerLoop(r, nil, nil, nil, nil, nil, WorkerIdentity{}, 1, cadence, cadence)
		w.runs.cadence = cadence
		err = w.startLeaseRenewal(h, 10*time.Second, false)
	} else {
		err = bootstrapRunLeaseRenewal(h, r, 10*time.Second, cadence, false, nil)
	}
	if err != nil {
		t.Fatal(err)
	}
	<-r.contexts
	return h, r
}
func waitIsolationSignal(t *testing.T, ch <-chan struct{}, message string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(3 * time.Second):
		t.Fatal(message)
	}
}
func TestRenewalAcknowledgmentIndependentOfPhysicalRecorder(t *testing.T) {
	for _, pool := range []bool{false, true} {
		name := "standalone"
		if pool {
			name = "pool"
		}
		t.Run(name, func(t *testing.T) {
			h, r := newIsolationGrant(t, 80*time.Millisecond, pool)
			entered, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			unblock := func() { once.Do(func() { close(release) }) }
			t.Cleanup(unblock)
			var callbackDone atomic.Bool
			closeSink, err := h.renewal.observer.subscribe(h.binding.Lease, func(reply LeaseRenewal) error {
				if reply.ServerTime.Equal(r.base.Add(time.Millisecond)) {
					return nil
				}
				close(entered)
				<-release
				callbackDone.Store(true)
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { unblock(); closeSink() }()
			done := make(chan error, 1)
			go func() { done <- signalRunLeaseRenewal(h, nil) }()
			rpc := <-r.contexts
			waitIsolationSignal(t, entered, "rolling physical callback did not enter")
			// The raw RPC already returned. Keep physical persistence blocked until
			// the acknowledgment context finishes: by acceptance or its deadline.
			waitIsolationSignal(t, rpc.Done(), "acknowledgment context did not finish")
			select {
			case err := <-done:
				if err != nil {
					t.Errorf("successful raw RPC revoked while physical observer remained blocked: %v", err)
				}
			case <-time.After(time.Second):
				t.Error("physical observer withheld renewal acknowledgment")
			}
			if callbackDone.Load() {
				t.Error("test released physical evidence before its authority assertion")
			}
			if err := h.LossError(); err != nil {
				t.Errorf("physical observer latency revoked a healthy confirmed grant: %v", err)
			}
		})
	}
}

func TestTerminalAdmissionJoinsAuthorityNotPhysicalRecorder(t *testing.T) {
	h, r := newIsolationGrant(t, 80*time.Millisecond, false)
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	defer unblock()
	closeSink, err := h.renewal.observer.subscribe(h.binding.Lease, func(reply LeaseRenewal) error {
		if reply.ServerTime.Equal(r.base.Add(time.Millisecond)) {
			return nil
		}
		close(entered)
		<-release
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { unblock(); closeSink() }()
	renewed := make(chan error, 1)
	go func() { renewed <- signalRunLeaseRenewal(h, nil) }()
	rpc := <-r.contexts
	waitIsolationSignal(t, entered, "rolling physical recorder did not enter")
	var calls atomic.Int32
	reported := make(chan error, 1)
	go func() {
		reported <- guardTaskSource(&terminalCountingSource{calls: &calls}, h).Complete(h.Context(), h.binding.Lease.Token, executor.RunResult{})
	}()
	waitIsolationSignal(t, rpc.Done(), "authority acknowledgment did not finish")
	select {
	case err := <-reported:
		if err != nil {
			t.Errorf("terminal admission joined optional recorder rather than accepted authority: %v", err)
		}
	case <-time.After(time.Second):
		t.Error("physical recorder withheld terminal authority join")
	}
	if calls.Load() != 1 {
		t.Errorf("terminal report withheld after successful raw authority renewal: calls=%d", calls.Load())
	}
	unblock()
	select {
	case <-renewed:
	case <-time.After(time.Second):
		t.Fatal("renewal did not drain after recorder release")
	}
}

// The wrapper retains the real managed record fixture and lets the test inspect
// ordering without changing or mocking the controller's acknowledgment path.
type isolationManagedRecorder struct {
	blockOnce    sync.Once
	writes       atomic.Int32
	blockEntered chan struct{}
	blockRelease chan struct{}
	executor.LeaseWorkspaceProvisioner
	handle    *LeaseHandle
	raw       *renewalIsolationAuthority
	beforeAck atomic.Bool
	persisted chan time.Time
	positive  chan string
}

func (p *isolationManagedRecorder) ScopeManagedLease(ref executor.LeaseRef, cadence time.Duration, anchor time.Time) (executor.LeaseWorkspaceProvisioner, error) {
	scoped, err := p.LeaseWorkspaceProvisioner.ScopeManagedLease(ref, cadence, anchor)
	if err != nil {
		return nil, err
	}
	p.LeaseWorkspaceProvisioner = scoped
	return p, nil
}
func (p *isolationManagedRecorder) RecordWorkspaceRenewal(ctx context.Context, ws *executor.Workspace, ref executor.LeaseRef, anchor time.Time) error {
	p.handle.renewal.mu.Lock()
	epoch := p.handle.renewal.epoch
	p.handle.renewal.mu.Unlock()
	ordinalSigned := anchor.Sub(p.raw.base) / time.Millisecond
	if ordinalSigned < 0 {
		return errors.New("workspace renewal anchor predates fixture base")
	}
	ordinal := uint64(ordinalSigned)
	if ordinal > 1 && p.blockEntered != nil {
		p.blockOnce.Do(func() { close(p.blockEntered); <-p.blockRelease })
	}
	if epoch < ordinal {
		p.beforeAck.Store(true)
	}
	if err := p.LeaseWorkspaceProvisioner.RecordWorkspaceRenewal(ctx, ws, ref, anchor); err != nil {
		return err
	}
	p.writes.Add(1)
	p.persisted <- anchor
	return nil
}
func (p *isolationManagedRecorder) RecordWorkspaceDisposition(ctx context.Context, ws *executor.Workspace, value string) error {
	if value == executor.WorktreeCleanupReady || value == executor.WorktreeInspectionOnly {
		p.positive <- value
	}
	return p.LeaseWorkspaceProvisioner.RecordWorkspaceDisposition(ctx, ws, value)
}
func TestWorkspaceRenewalEvidenceAfterAcceptancePersistsLatest(t *testing.T) {
	h, r := newIsolationGrant(t, time.Second, false)
	provider := &isolationManagedRecorder{LeaseWorkspaceProvisioner: newGuardContractManagedProvider(t), handle: h, raw: r, persisted: make(chan time.Time, 16), positive: make(chan string, 2)}
	// Scope through the production acquisition wrapper; initial admission evidence
	// still must be durable when Provision returns.
	scoped, p := scopeRunWorkspace(provider, h)
	ws, err := scoped.Provision(h.Context(), executor.ProvisionOpts{RunID: h.binding.Run.RunID, TaskID: h.binding.TaskID, Lease: h.binding.Lease})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := p.closeObservation(); err != nil {
			t.Error(err)
		}
	}()
	for i := 0; i < 3; i++ {
		if err := signalRunLeaseRenewal(h, nil); err != nil {
			t.Fatal(err)
		}
		<-r.contexts
	}
	// Latest evidence must drain even without another tick.
	if err := p.closeObservation(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(filepath.Dir(ws.RootDir), "record.json"))
	if err != nil {
		t.Fatal(err)
	}
	var record executor.WorktreeRecord
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatal(err)
	}
	latest := r.base.Add(time.Duration(r.calls.Load()) * time.Millisecond)
	if !record.LastRenewalServerTime.Equal(latest) {
		t.Errorf("latest accepted epoch did not land before close: got %v want %v", record.LastRenewalServerTime, latest)
	}
	if provider.beforeAck.Load() {
		t.Error("physical workspace evidence was recorded before controller acceptance")
	}
}

func TestWorkspaceRenewalCoalescesBlockedEvidenceInEpochOrder(t *testing.T) {
	h, r := newIsolationGrant(t, 80*time.Millisecond, false)
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	defer unblock()
	provider := &isolationManagedRecorder{LeaseWorkspaceProvisioner: newGuardContractManagedProvider(t), handle: h, raw: r, persisted: make(chan time.Time, 16), positive: make(chan string, 2), blockEntered: entered, blockRelease: release}
	scoped, p := scopeRunWorkspace(provider, h)
	ws, err := scoped.Provision(h.Context(), executor.ProvisionOpts{RunID: h.binding.Run.RunID, TaskID: h.binding.TaskID, Lease: h.binding.Lease})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		unblock()
		if err := p.closeObservation(); err != nil {
			t.Error(err)
		}
	}()
	done := make(chan error, 4)
	go func() { done <- signalRunLeaseRenewal(h, nil) }()
	waitIsolationSignal(t, entered, "first physical callback did not enter")
	for i := 0; i < 3; i++ {
		go func() { done <- signalRunLeaseRenewal(h, nil) }()
	}
	for i := 0; i < 4; i++ {
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("blocked evidence prevented independent acceptance of renewal: %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Error("bounded evidence queue back-pressured acknowledgment")
			unblock()
		}
	}
	unblock()
	if err := p.closeObservation(); err != nil {
		t.Fatal(err)
	}
	var previous time.Time
	for len(provider.persisted) > 0 {
		anchor := <-provider.persisted
		if !previous.IsZero() && anchor.Before(previous) {
			t.Errorf("physical renewal epochs regressed: %v before %v", anchor, previous)
		}
		previous = anchor
	}
	latest := r.base.Add(time.Duration(r.calls.Load()) * time.Millisecond)
	data, err := os.ReadFile(filepath.Join(filepath.Dir(ws.RootDir), "record.json"))
	if err != nil {
		t.Fatal(err)
	}
	var record executor.WorktreeRecord
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatal(err)
	}
	if !record.LastRenewalServerTime.Equal(latest) {
		t.Errorf("coalesced latest evidence did not land without another heartbeat: got %v want %v", record.LastRenewalServerTime, latest)
	}
	if n := provider.writes.Load(); n > 3 {
		t.Errorf("evidence queue retained intermediate epochs rather than one in-flight plus latest pending: physical writes=%d", n)
	}
	if provider.beforeAck.Load() {
		t.Error("coalesced physical evidence preceded acknowledgment")
	}
}

func TestWorkspaceRenewalPositiveDispositionWaitsForRecorder(t *testing.T) {
	h, r := newIsolationGrant(t, time.Second, false)
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	defer unblock()
	provider := &isolationManagedRecorder{LeaseWorkspaceProvisioner: newGuardContractManagedProvider(t), handle: h, raw: r, persisted: make(chan time.Time, 16), positive: make(chan string, 2), blockEntered: entered, blockRelease: release}
	scoped, p := scopeRunWorkspace(provider, h)
	ws, err := scoped.Provision(h.Context(), executor.ProvisionOpts{RunID: h.binding.Run.RunID, TaskID: h.binding.TaskID, Lease: h.binding.Lease})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		unblock()
		if err := p.closeObservation(); err != nil {
			t.Error(err)
		}
	}()
	renewed := make(chan error, 1)
	go func() { renewed <- signalRunLeaseRenewal(h, nil) }()
	waitIsolationSignal(t, entered, "physical writer did not enter")
	recovery := executor.NewWorkspaceRecoveryState(false)
	recovery.TerminalConfirmed()
	prepared := make(chan error, 1)
	go func() { _, err := recovery.PrepareCleanup(h.Context(), scoped, ws); prepared <- err }()
	returned := false
	select {
	case value := <-provider.positive:
		t.Errorf("PrepareCleanup certified %s while physical writer was still admitted", value)
	case err := <-prepared:
		returned = true
		t.Errorf("PrepareCleanup returned before physical writer drained: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	unblock()
	select {
	case <-renewed:
	case <-time.After(2 * time.Second):
		t.Fatal("renewal failed to drain")
	}
	if !returned {
		select {
		case err := <-prepared:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("positive disposition did not resume after drain")
		}
	}
}

func TestRenewalPressureConfirmedExpiryBackstop(t *testing.T) {
	h := newLeaseHandle(t.Context(), executor.LeaseBinding{ExecutionID: "pressure", TaskID: "subject", Lease: executor.LeaseRef{Token: "pressure-grant", Generation: "1"}}, nil, nil)
	defer h.Retire()
	now := time.Now()
	c := newRenewalController(h, renewalFunc(func(_ context.Context, ref executor.LeaseRef) (LeaseRenewal, error) {
		return LeaseRenewal{Lease: ref, ServerTime: now, ExpiresAt: now.Add(time.Second)}, nil
	}), 100*time.Millisecond)
	c.now = func() time.Time { return now }
	// Simulate runtime pressure delaying watchdog dispatch beyond confirmed expiry.
	// The synchronous admission check must fail without help from that callback.
	c.schedule = func(time.Duration, func()) renewalTimer { return renewalManualTimer{} }
	if err := c.admit(time.Second, false); err != nil {
		t.Fatal(err)
	}
	defer c.stop()
	now = now.Add(time.Second)
	if h.Active() {
		t.Error("delayed watchdog still advertises an expired confirmed grant as active")
	}
	if err := h.Check(); !errors.Is(err, executor.ErrLeaseLost) {
		t.Errorf("effect admitted past confirmed expiry when watchdog dispatch was delayed: %v", err)
	}
}
