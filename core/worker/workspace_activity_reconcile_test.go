//go:build unix

package worker

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/testutil/workspacerecordfake"
)

type activityProgressBackend struct {
	*trustBackend
	beforeProgress func(string)
}

func (b *activityProgressBackend) Progress(ctx context.Context, token string, percent int, message string) error {
	b.beforeProgress(message)
	return b.trustBackend.Progress(ctx, token, percent, message)
}

type activityPendingCheckpoints struct {
	*invocationStore
	beforeDispatch func()
}

func (s *activityPendingCheckpoints) SaveCheckpoint(ctx context.Context, cp executor.GateCheckpoint) error {
	for _, invocation := range cp.Invocations {
		if invocation.Status == executor.GateInvocationPending {
			s.beforeDispatch()
			break
		}
	}
	return s.invocationStore.SaveCheckpoint(ctx, cp)
}

type activityProvisioner struct {
	*leaseWorkspaceProvisioner
	executor.WorkspaceRenewalRecorder
	afterProvision func(*executor.Workspace)
}

func (p activityProvisioner) Provision(ctx context.Context, opts executor.ProvisionOpts) (*executor.Workspace, error) {
	ws, err := p.leaseWorkspaceProvisioner.Provision(ctx, opts)
	if err == nil {
		p.afterProvision(ws)
	}
	return ws, err
}

type activityRecordResult struct {
	call workspacerecordfake.Call
	err  error
}

func takeActivityRecord(t *testing.T, observed <-chan activityRecordResult) activityRecordResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	select {
	case entry := <-observed:
		return entry
	case <-ctx.Done():
		t.Fatal("missing workspace renewal recording")
		return activityRecordResult{}
	}
}

func readActivityRecord(t *testing.T, ws *executor.Workspace) executor.WorktreeRecord {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(filepath.Dir(ws.RootDir), "record.json"))
	if err != nil {
		t.Fatal(err)
	}
	var record executor.WorktreeRecord
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatal(err)
	}
	return record
}

func TestLiveWorkspaceReadiness(t *testing.T) {
	testLiveWorkspaceReaders(t, "provisioning", "engine")
}

func TestLiveWorkspaceGateSnapshot(t *testing.T) {
	testLiveWorkspaceReaders(t, "workflow_gate", "flat_gate")
}

func testLiveWorkspaceReaders(t *testing.T, readers ...string) {
	t.Helper()
	for _, reader := range readers {
		t.Run(reader, func(t *testing.T) {
			for _, fault := range []string{"transient", "persistent", "identity", "quarantine"} {
				t.Run(fault, func(t *testing.T) {
					runLiveWorkspaceReader(t, reader, fault)
				})
			}
		})
	}
}

func runLiveWorkspaceReader(t *testing.T, reader, fault string) {
	t.Helper()
	f := newTrustWorkspace(t, true)
	switch reader {
	case "workflow_gate":
		f.lease.Workflow.ProcessYAML = `process: {name: activity}
initial: working
states:
 - {name: working, executor_action: execute}
 - {name: waiting}
 - {name: checking}
 - {name: delivered, terminal: true, terminal_kind: success}
transitions:
 - {from: working, to: [waiting]}
 - {from: waiting, to: [checking]}
 - {from: checking, to: [delivered]}
gates: {observation: {}}
gate_bindings:
 - {transition: {from: checking, to: delivered}, gate: observation, auto: true}
`
	case "flat_gate":
		f.lease.Workflow = nil
		f.lease.Contract.GateNames = []string{"observation"}
	}

	h, controller, clock := resultAuthority(t, f)
	f.lease.ExecutionID = h.Binding().ExecutionID
	observed := make(chan activityRecordResult, 8)
	provider := workspacerecordfake.New(f.provider, func(executor.LeaseRef) workspacerecordfake.Hooks {
		return workspacerecordfake.Hooks{
			Before: func(call workspacerecordfake.Call) context.Context {
				if call.Ordinal == 2 || (fault == "persistent" && call.Ordinal > 2) {
					expired, cancel := context.WithDeadline(call.Context, time.Unix(1, 0))
					cancel()
					return expired
				}
				return nil
			},
			After: func(call workspacerecordfake.Call, err error) {
				observed <- activityRecordResult{call, err}
			},
		}
	})
	_, scoped := scopeRunWorkspace(provider, h)
	defer func() {
		// A reconciled transient failure leaves nothing outstanding; the refusing
		// controls keep their recording refusal (the injected deadline or the
		// quarantine) until close reports it.
		err := scoped.closeObservation()
		if fault == "transient" && err != nil {
			t.Errorf("close observation after reconciled transient failure: %v", err)
		}
		if fault != "transient" && err == nil {
			t.Errorf("close observation after refused %s failure reported no recording refusal", fault)
		}
	}()
	recorder := scoped.provider.(*workspacerecordfake.Provider)
	var ws *executor.Workspace
	var initial, accepted time.Time
	var injected bool
	inject := func() {
		if injected {
			return
		}
		injected = true
		clock.advance(time.Second)
		if err := controller.renew(false, false); err != nil {
			t.Fatal(err)
		}
		failed := takeActivityRecord(t, observed)
		accepted = failed.call.Anchor
		if failed.call.Ordinal != 2 || !errors.Is(failed.err, context.DeadlineExceeded) {
			t.Fatalf("fault did not reach the real recorder: call=%d err=%v", failed.call.Ordinal, failed.err)
		}
		dir := filepath.Dir(ws.RootDir)
		if _, err := os.Stat(filepath.Join(dir, "activity-stale.json")); err != nil || !executor.WorktreeRecordActivityStale(ws.RootDir) {
			t.Fatalf("recording failure did not latch: %v", err)
		}
		if err := h.Check(); err != nil {
			t.Fatalf("recording failure revoked confirmed authority: %v", err)
		}
		record := readActivityRecord(t, ws)
		if !record.LastRenewalServerTime.Equal(initial) || !accepted.After(initial) {
			t.Fatalf("fault did not leave the old anchor: durable=%v initial=%v accepted=%v", record.LastRenewalServerTime, initial, accepted)
		}
		switch fault {
		case "identity":
			record.LeaseGeneration = "other"
			data, err := json.Marshal(record)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "record.json"), data, 0600); err != nil {
				t.Fatal(err)
			}
		case "quarantine":
			if err := os.WriteFile(filepath.Join(dir, "quarantine.json"), []byte("{}"), 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	checkReplay := func() {
		t.Helper()
		replay := takeActivityRecord(t, observed)
		record := readActivityRecord(t, ws)
		if replay.call.Ordinal != 3 || replay.err != nil || !replay.call.Anchor.Equal(accepted) ||
			!record.LastRenewalServerTime.Equal(accepted) || executor.WorktreeRecordActivityStale(ws.RootDir) ||
			recorder.MaximumConcurrent() != 1 {
			t.Fatalf("reader admitted without a serial durable replay: call=%d err=%v durable=%v accepted=%v stale=%t concurrency=%d",
				replay.call.Ordinal, replay.err, record.LastRenewalServerTime, accepted, executor.WorktreeRecordActivityStale(ws.RootDir), recorder.MaximumConcurrent())
		}
	}
	afterProvision := func(provisioned *executor.Workspace) {
		ws = provisioned
		first := takeActivityRecord(t, observed)
		if first.call.Ordinal != 1 || first.err != nil {
			t.Fatalf("initial observation failed: call=%d err=%v", first.call.Ordinal, first.err)
		}
		initial = first.call.Anchor
		if reader == "provisioning" {
			inject()
		}
	}

	backend := &activityProgressBackend{trustBackend: &trustBackend{}, beforeProgress: func(message string) {
		var progress struct {
			State string `json:"workflow_state"`
		}
		if json.Unmarshal([]byte(message), &progress) == nil &&
			((reader == "engine" && progress.State == "working") ||
				(reader == "workflow_gate" && progress.State == "checking")) {
			inject()
		}
	}}
	engine := &trustEngine{run: func(*executor.Workspace) {
		if reader == "provisioning" || reader == "engine" {
			if fault != "transient" {
				t.Fatalf("readiness admitted an engine under %s", fault)
			}
			checkReplay()
		}
	}}
	gateCalls := 0
	gates := &wfMockGateRunner{fn: func(_ context.Context, names []string, output gate.StageOutput) (*gate.RunResult, error) {
		if len(names) != 1 || names[0] != "observation" {
			t.Fatalf("unexpected gate roster %v", names)
		}
		gateCalls++
		if fault != "transient" {
			t.Fatalf("snapshot admitted a gate under %s", fault)
		}
		checkReplay()
		input, ok := output.Data.(WorkflowGateInput)
		if !ok || input.Root != ws.RootDir || !input.WorkspaceManaged || input.WorkspaceSnapshot == nil {
			t.Fatalf("gate did not receive the allocated managed workspace: %+v", output.Data)
		}
		ref := input.WorkspaceSnapshot.ResultRef
		if ref.Branch != ws.ManagedIdentity.Branch || ref.BaseCommit != f.base || ref.HeadCommit != f.base ||
			ref.RepositoryCommonDir != ws.ManagedIdentity.RepositoryCommonDir {
			t.Fatalf("gate snapshot has wrong result ref: %+v", ref)
		}
		return approveResult(names[0]), nil
	}}
	factory := func(string) (executor.RuntimeEngine, error) { return engine, nil }
	config := RunOnceConfig{Reporter: backend}
	switch reader {
	case "workflow_gate":
		config.Checkpoints = newInvocationStore("activity")
	case "flat_gate":
		config.Checkpoints = &activityPendingCheckpoints{newInvocationStore("activity"), inject}
	}
	deps, err := bindRunReporting(config, h, activityProvisioner{scoped, recorder, afterProvision}, 1, "workspace_result")
	if err != nil {
		t.Fatal(err)
	}
	deps.workspace, deps.factory, deps.gates = scoped, factory, newGuardedRunGates(gates, h, deps.session)
	deps.workflow = NewWorkflowRunner(deps.source, deps.factory, deps.provisioner, deps.gates)
	deps.workflow.managedWorkspace = true
	deps.workflow.SetCheckpointStore(deps.checkpoints)
	// Hold entry confirmation steady in this fixture, so no entry renewal can
	// repair the injected recording failure or replace the anchor under test.
	ctx := executor.WithManagedEntryCheck(h.Context(), context.Cause)
	ctx = executor.WithRunEventSession(ctx, deps.session)
	runErr := NewRunOnceExecutor(config).runBody(ctx, f.lease, h, nil, deps)
	if !injected {
		t.Fatalf("run missed the reader's fault injection: %v", runErr)
	}
	if fault == "transient" {
		if runErr != nil {
			t.Fatalf("transient recording failure refused %s: %v", reader, runErr)
		}
		wantGates := 0
		if reader == "workflow_gate" || reader == "flat_gate" {
			wantGates = 1
		}
		if engine.calls != 1 || gateCalls != wantGates || len(backend.results) != 1 || len(backend.reasons) != 0 || recorder.Calls() != 3 {
			t.Fatalf("wrong successful effects: engines=%d gates=%d completes=%d failures=%d records=%d",
				engine.calls, gateCalls, len(backend.results), len(backend.reasons), recorder.Calls())
		}
		return
	}

	wantEngineCalls := 0
	if reader == "workflow_gate" || reader == "flat_gate" {
		wantEngineCalls = 1
		var recovery *executor.WorkspaceResultRecoveryError
		if !errors.As(runErr, &recovery) {
			t.Fatalf("gate snapshot refusal lost typed recovery: %v", runErr)
		}
	} else {
		var provision *executor.WorkspaceProvisionError
		if !errors.As(runErr, &provision) {
			t.Fatalf("readiness refusal lost typed provisioning error: %v", runErr)
		}
	}
	if fault == "persistent" && !strings.Contains(runErr.Error(), "stale") {
		t.Fatalf("persistent recording failure did not retain stale refusal: %v", runErr)
	}
	if engine.calls != wantEngineCalls || gateCalls != 0 || len(backend.auditRecords) != 0 || len(backend.results) != 0 {
		t.Fatalf("refusal admitted an effect: engines=%d gates=%d audits=%d completes=%d",
			engine.calls, gateCalls, len(backend.auditRecords), len(backend.results))
	}
	record := readActivityRecord(t, ws)
	if !record.LastRenewalServerTime.Equal(initial) || !executor.WorktreeRecordActivityStale(ws.RootDir) {
		t.Fatalf("refusal cleared stale evidence: anchor=%v initial=%v", record.LastRenewalServerTime, initial)
	}
	if fault == "identity" && record.LeaseGeneration != "other" {
		t.Fatal("refusal rewrote the mismatched identity")
	}
	if fault == "quarantine" {
		if _, err := os.Stat(filepath.Join(filepath.Dir(ws.RootDir), "quarantine.json")); err != nil {
			t.Fatalf("refusal cleared quarantine: %v", err)
		}
	}
}

func TestLiveWorkspaceActivityReplayOrdering(t *testing.T) {
	for _, scenario := range []string{"newer_renewal", "observation_hold", "cancel"} {
		t.Run(scenario, func(t *testing.T) {
			testLiveWorkspaceActivityReplay(t, scenario)
		})
	}
}

// deferredChildCancelContext models the ordering window between a caller
// context's Done closing and its registered child being cancelled. WithCancel
// arranges the child cancellation through AfterFunc; this context holds that
// callback, so the child stays live after the caller is done. That is exactly
// the state the reader reaches when it wakes on the caller's Done before
// cancellation has propagated to the request's derived context.
type deferredChildCancelContext struct {
	done chan struct{}
	mu   sync.Mutex
	err  error
	run  func()
}

func newDeferredChildCancelContext() *deferredChildCancelContext {
	return &deferredChildCancelContext{done: make(chan struct{})}
}
func (c *deferredChildCancelContext) Deadline() (time.Time, bool) { return time.Time{}, false }
func (c *deferredChildCancelContext) Done() <-chan struct{}       { return c.done }
func (c *deferredChildCancelContext) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}
func (c *deferredChildCancelContext) Value(any) any { return nil }
func (c *deferredChildCancelContext) AfterFunc(f func()) func() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		go f()
		return func() bool { return false }
	}
	c.run = f
	return func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.run == nil {
			return false
		}
		c.run = nil
		return true
	}
}

// cancel marks the context done without releasing the held child cancellation.
func (c *deferredChildCancelContext) cancel() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err == nil {
		c.err = context.Canceled
		close(c.done)
	}
}

// TestLiveWorkspaceActivityOwnerCancelBeforeChild proves deterministically that
// an owner whose own wait ended because its caller context is done abandons the
// working writer with the observation hold, even though cancellation has not yet
// reached the request's derived context. It reproduces the real cancel scenario
// without repetition: the caller context's Done closes while its child's
// cancellation callback is held, and the real recorder is parked in the
// workspacerecordfake hooks.
func TestLiveWorkspaceActivityOwnerCancelBeforeChild(t *testing.T) {
	f := newTrustWorkspace(t, true)
	h, controller, clock := resultAuthority(t, f)
	parked := make(chan struct{})
	releaseWrite := make(chan struct{})
	releaseReturn := make(chan struct{})
	unparkWrite := sync.OnceFunc(func() { close(releaseWrite) })
	unparkReturn := sync.OnceFunc(func() { close(releaseReturn) })
	observed := make(chan activityRecordResult, 8)
	var dispositions atomic.Int32
	provider := workspacerecordfake.New(&resultDispositionCounter{f.provider, &dispositions}, func(executor.LeaseRef) workspacerecordfake.Hooks {
		return workspacerecordfake.Hooks{
			Before: func(call workspacerecordfake.Call) context.Context {
				switch call.Ordinal {
				case 2:
					expired, cancel := context.WithDeadline(call.Context, time.Unix(1, 0))
					cancel()
					return expired
				case 3:
					close(parked)
					<-releaseWrite
					// Model admitted physical I/O that completes despite cancellation.
					return context.WithoutCancel(call.Context)
				}
				return nil
			},
			After: func(call workspacerecordfake.Call, err error) {
				observed <- activityRecordResult{call, err}
				if call.Ordinal == 3 {
					// Hold the writer beyond publication so the observation hold is
					// observable before the subscription retires it.
					<-releaseReturn
				}
			},
		}
	})
	scoped, p := scopeRunWorkspace(provider, h)
	defer func() {
		unparkWrite()
		unparkReturn()
		_ = p.closeObservation()
	}()
	ref := h.Binding().Lease
	ws, err := scoped.Provision(h.Context(), executor.ProvisionOptsFromLease(*f.lease))
	if err != nil {
		t.Fatal(err)
	}
	if first := takeActivityRecord(t, observed); first.call.Ordinal != 1 || first.err != nil {
		t.Fatalf("initial recording failed: ordinal=%d err=%v", first.call.Ordinal, first.err)
	}
	clock.advance(time.Second)
	if err := controller.renew(false, false); err != nil {
		t.Fatal(err)
	}
	failed := takeActivityRecord(t, observed)
	if !errors.Is(failed.err, context.DeadlineExceeded) || !executor.WorktreeRecordActivityStale(ws.RootDir) {
		t.Fatalf("failed attempt did not latch: %v", failed.err)
	}
	caller := newDeferredChildCancelContext()
	requestCtx, requestCancel := context.WithCancel(caller)
	defer requestCancel()
	subscription, request, cancelReplay, err := p.captureWorkspaceActivity(requestCtx, ws, ref)
	if err != nil {
		t.Fatal(err)
	}
	if cancelReplay == nil {
		t.Fatal("fresh live replay did not capture an owner")
	}
	defer cancelReplay()
	waitIsolationSignal(t, parked, "live replay did not start")
	// The caller is done, but its child's cancellation callback is still held.
	caller.cancel()
	if err := p.joinWorkspaceActivity(caller, subscription, request, true); err == nil {
		t.Fatal("owner cancellation was not refused")
	}
	unparkWrite()
	if replay := takeActivityRecord(t, observed); replay.call.Ordinal != 3 || replay.err != nil {
		t.Fatalf("late write did not complete: ordinal=%d err=%v", replay.call.Ordinal, replay.err)
	}
	if !executor.WorktreeRecordActivityStale(ws.RootDir) {
		t.Fatal("owner-cancelled replay did not retain its unjoined writer hold")
	}
	assertRetained := func() {
		t.Helper()
		if err := p.RecordWorkspaceDisposition(h.Context(), ws, executor.WorktreeRecoveryUnsettled); err == nil {
			t.Fatal("owner-cancelled replay allowed disposition")
		}
		if err := p.Cleanup(h.Context(), ws); err == nil {
			t.Fatal("owner-cancelled replay allowed cleanup")
		}
		if dispositions.Load() != 0 {
			t.Fatalf("owner-cancelled replay recorded %d dispositions", dispositions.Load())
		}
	}
	assertRetained()
	unparkReturn()
	waitIsolationSignal(t, subscription.done, "late recorder did not join")
	assertRetained()
}

func TestLiveWorkspaceActivitySkipsHealthyReaders(t *testing.T) {
	f := newTrustWorkspace(t, true)
	ws, err := f.provider.Provision(t.Context(), executor.ProvisionOptsFromLease(*f.lease))
	if err != nil {
		t.Fatal(err)
	}
	probe := &resultForwardProbe{}
	ctx := executor.WithWorkspaceActivityReconciliation(t.Context(), probe)
	for _, managed := range []bool{true, false} {
		ref := executor.ProvisionOptsFromLease(*f.lease).Lease
		if err := executor.ValidateWorkspaceReadiness(ctx, ws, ref, managed); err != nil {
			t.Fatal(err)
		}
		if snapshot, err := executor.CaptureWorkspaceGateSnapshot(ctx, ws, ref, managed); err != nil || (snapshot != nil) != managed {
			t.Fatalf("managed=%t snapshot=%+v err=%v", managed, snapshot, err)
		}
	}
	if probe.calls != 0 {
		t.Fatalf("healthy readers requested %d replays", probe.calls)
	}
}

func testLiveWorkspaceActivityReplay(t *testing.T, scenario string) {
	t.Helper()
	f := newTrustWorkspace(t, true)
	h, controller, clock := resultAuthority(t, f)
	parked := make(chan struct{})
	releaseWrite, releaseReturn := make(chan struct{}), make(chan struct{})
	unparkWrite := sync.OnceFunc(func() { close(releaseWrite) })
	unparkReturn := sync.OnceFunc(func() { close(releaseReturn) })
	observed := make(chan activityRecordResult, 8)
	var dispositions atomic.Int32
	provider := workspacerecordfake.New(&resultDispositionCounter{f.provider, &dispositions}, func(executor.LeaseRef) workspacerecordfake.Hooks {
		return workspacerecordfake.Hooks{
			Before: func(call workspacerecordfake.Call) context.Context {
				switch call.Ordinal {
				case 2:
					expired, cancel := context.WithDeadline(call.Context, time.Unix(1, 0))
					cancel()
					return expired
				case 3:
					close(parked)
					<-releaseWrite
					if scenario == "cancel" {
						// Model admitted physical I/O that succeeds despite cancellation.
						return context.WithoutCancel(call.Context)
					}
				}
				return nil
			},
			After: func(call workspacerecordfake.Call, err error) {
				observed <- activityRecordResult{call, err}
				if scenario == "cancel" && call.Ordinal == 3 {
					<-releaseReturn
				}
			},
		}
	})
	scoped, p := scopeRunWorkspace(provider, h)
	defer func() {
		unparkWrite()
		unparkReturn()
		_ = p.closeObservation()
	}()
	ref := h.Binding().Lease
	ws, err := scoped.Provision(h.Context(), executor.ProvisionOptsFromLease(*f.lease))
	if err != nil {
		t.Fatal(err)
	}
	if first := takeActivityRecord(t, observed); first.call.Ordinal != 1 || first.err != nil {
		t.Fatalf("initial recording failed: ordinal=%d err=%v", first.call.Ordinal, first.err)
	}
	renew := func() {
		t.Helper()
		clock.advance(time.Second)
		if err := controller.renew(false, false); err != nil {
			t.Fatal(err)
		}
	}
	renew()
	failed := takeActivityRecord(t, observed)
	if !errors.Is(failed.err, context.DeadlineExceeded) || !executor.WorktreeRecordActivityStale(ws.RootDir) {
		t.Fatalf("failed attempt did not latch: %v", failed.err)
	}

	ctx, cancel := context.WithCancel(executor.WithWorkspaceActivityReconciliation(h.Context(), p))
	defer cancel()
	result := make(chan error, 1)
	go func() { result <- executor.ValidateWorkspaceReadiness(ctx, ws, ref, true) }()
	waitIsolationSignal(t, parked, "live replay did not start")
	join := func() error {
		t.Helper()
		deadline, stop := context.WithTimeout(t.Context(), 5*time.Second)
		defer stop()
		select {
		case err := <-result:
			return err
		case <-deadline.Done():
			t.Fatal("live reader did not return")
			return nil
		}
	}

	switch scenario {
	case "newer_renewal":
		renew()
	case "observation_hold":
		release := executor.HoldWorkspaceObservation(ws.RootDir)
		defer release()
	case "cancel":
		cancel()
		if err := join(); err == nil || !strings.Contains(err.Error(), "activity is stale") {
			t.Fatalf("canceled live reader did not refuse: %v", err)
		}
	}
	unparkWrite()
	replay := takeActivityRecord(t, observed)
	if replay.call.Ordinal != 3 || replay.err != nil || !replay.call.Anchor.Equal(failed.call.Anchor) {
		t.Fatalf("live replay changed the fixed anchor: ordinal=%d anchor=%v err=%v", replay.call.Ordinal, replay.call.Anchor, replay.err)
	}
	switch scenario {
	case "newer_renewal":
		if err := join(); err != nil {
			t.Fatal(err)
		}
		next := takeActivityRecord(t, observed)
		if next.call.Ordinal != 4 || next.err != nil || !next.call.Anchor.After(replay.call.Anchor) ||
			!readActivityRecord(t, ws).LastRenewalServerTime.Equal(next.call.Anchor) {
			t.Fatalf("newer renewal did not record after live replay: ordinal=%d anchor=%v err=%v", next.call.Ordinal, next.call.Anchor, next.err)
		}
	case "observation_hold":
		if err := join(); err == nil || !strings.Contains(err.Error(), "activity is stale") {
			t.Fatalf("successful replay waived the independent hold: %v", err)
		}
	case "cancel":
		if _, err := os.Lstat(filepath.Join(filepath.Dir(ws.RootDir), "activity-stale.json")); !os.IsNotExist(err) {
			t.Fatalf("late write did not clear its recording marker: %v", err)
		}
		if !executor.WorktreeRecordActivityStale(ws.RootDir) {
			t.Fatal("canceled replay did not retain its unjoined writer hold")
		}
		assertRetained := func() {
			t.Helper()
			if err := p.RecordWorkspaceDisposition(h.Context(), ws, executor.WorktreeRecoveryUnsettled); err == nil {
				t.Fatal("canceled replay allowed disposition")
			}
			if err := p.Cleanup(h.Context(), ws); err == nil {
				t.Fatal("canceled replay allowed cleanup")
			}
			if _, err := os.Stat(ws.RootDir); err != nil || dispositions.Load() != 0 {
				t.Fatalf("canceled replay did not retain the workspace: stat=%v dispositions=%d", err, dispositions.Load())
			}
		}
		assertRetained()
		p.observer.mu.Lock()
		subscription := p.observer.subscriptions[ref]
		p.observer.mu.Unlock()
		unparkReturn()
		waitIsolationSignal(t, subscription.done, "late recorder did not join")
		assertRetained()
	}
	if maximum := p.provider.(*workspacerecordfake.Provider).MaximumConcurrent(); maximum != 1 {
		t.Fatalf("live replay had %d concurrent recorders", maximum)
	}
}
