package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	coreworker "wefthq.dev/weft/core/worker"
)

// e2eBackend records worker lifecycle and task reporting calls and supports
// signalling via channels for synchronisation in E2E tests.
type e2eBackend struct {
	savedRun executor.RunBinding
	mu       sync.Mutex

	registerCalled atomic.Int32
	registerResp   coreworker.RegisterResponse
	// registeredIdentity captures the WorkerIdentity the worker loop forwards
	// to Register, so tests can assert the loop propagates the configured
	// identity (WorkerID/Engines/MaxParallel/Version) end-to-end. Guarded by mu.
	registeredIdentity coreworker.WorkerIdentity

	heartbeatResp coreworker.HeartbeatResponse

	leases   []*executor.TaskLease
	leaseIdx atomic.Int32

	ackedTokens     []string
	completedTokens []string
	completedResult *executor.RunResult
	failedTokens    []string
	failedReasons   []string
	escalatedTokens []string
	escalatedEvents []executor.EscalationEvent

	gateEvaluations            []executor.GateEvaluationRecord
	gateEvaluationCountsAtFail []int

	// doneCh is closed when Complete, Fail, or Escalate is called,
	// signalling that the test can proceed with assertions.
	doneCh chan struct{}
	// doneOnce ensures doneCh is closed exactly once.
	doneOnce sync.Once
}

func (b *e2eBackend) Register(_ context.Context, identity coreworker.WorkerIdentity) (coreworker.RegisterResponse, error) {
	b.registerCalled.Add(1)
	b.mu.Lock()
	b.registeredIdentity = identity
	b.mu.Unlock()
	return b.registerResp, nil
}

// getRegisteredIdentity returns the WorkerIdentity captured by the most recent
// Register call. Thread-safe.
func (b *e2eBackend) getRegisteredIdentity() coreworker.WorkerIdentity {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.registeredIdentity
}

// assertRegisteredIdentity fails the test unless Register was invoked with a
// WorkerIdentity equal to want. It validates that the worker loop forwards the
// identity it was constructed with (WorkerID/Engines/MaxParallel/Version) all
// the way to the remote provider backend's Register call.
func (b *e2eBackend) assertRegisteredIdentity(t *testing.T, want coreworker.WorkerIdentity) {
	t.Helper()
	if b.registerCalled.Load() == 0 {
		t.Fatal("Register was never called; worker loop did not register identity with the backend")
	}
	got := b.getRegisteredIdentity()
	if got.WorkerID != want.WorkerID {
		t.Errorf("registered WorkerID = %q, want %q", got.WorkerID, want.WorkerID)
	}
	if !reflect.DeepEqual(got.Engines, want.Engines) {
		t.Errorf("registered Engines = %v, want %v", got.Engines, want.Engines)
	}
	if got.MaxParallel != want.MaxParallel {
		t.Errorf("registered MaxParallel = %d, want %d", got.MaxParallel, want.MaxParallel)
	}
	if got.Version != want.Version {
		t.Errorf("registered Version = %q, want %q", got.Version, want.Version)
	}
}

func (b *e2eBackend) Heartbeat(_ context.Context) (coreworker.HeartbeatResponse, error) {
	return b.heartbeatResp, nil
}

func (b *e2eBackend) LeaseTask(_ context.Context) (*executor.TaskLease, error) {
	idx := int(b.leaseIdx.Add(1) - 1)
	if idx >= len(b.leases) {
		return nil, executor.ErrNoTasks
	}
	return b.leases[idx], nil
}

func (b *e2eBackend) AckTask(_ context.Context, leaseToken string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.ackedTokens = append(b.ackedTokens, leaseToken)
	return nil
}

func (b *e2eBackend) Progress(_ context.Context, _ string, _ int, _ string) error {
	return nil
}

func (b *e2eBackend) Complete(_ context.Context, leaseToken string, result executor.RunResult) error {
	b.mu.Lock()
	b.completedTokens = append(b.completedTokens, leaseToken)
	b.completedResult = &result
	b.mu.Unlock()
	b.doneOnce.Do(func() { close(b.doneCh) })
	return nil
}

func (b *e2eBackend) Fail(_ context.Context, leaseToken string, reason string) error {
	b.mu.Lock()
	b.gateEvaluationCountsAtFail = append(b.gateEvaluationCountsAtFail, len(b.gateEvaluations))
	b.failedTokens = append(b.failedTokens, leaseToken)
	b.failedReasons = append(b.failedReasons, reason)
	b.mu.Unlock()
	b.doneOnce.Do(func() { close(b.doneCh) })
	return nil
}

func (b *e2eBackend) RecordGateEvaluation(_ context.Context, record executor.GateEvaluationRecord) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.gateEvaluations = append(b.gateEvaluations, record)
	return nil
}

func (b *e2eBackend) Escalate(_ context.Context, leaseToken string, event executor.EscalationEvent) error {
	b.mu.Lock()
	b.escalatedTokens = append(b.escalatedTokens, leaseToken)
	b.escalatedEvents = append(b.escalatedEvents, event)
	b.mu.Unlock()
	b.doneOnce.Do(func() { close(b.doneCh) })
	return nil
}

func (b *e2eBackend) Close() error {
	return nil
}

// Thread-safe accessors for assertions.

func (b *e2eBackend) getAcked() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]string, len(b.ackedTokens))
	copy(out, b.ackedTokens)
	return out
}

func (b *e2eBackend) getCompleted() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]string, len(b.completedTokens))
	copy(out, b.completedTokens)
	return out
}

func (b *e2eBackend) getCompletedResult() *executor.RunResult {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.completedResult
}

func (b *e2eBackend) getFailed() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]string, len(b.failedTokens))
	copy(out, b.failedTokens)
	return out
}

func (b *e2eBackend) getEscalated() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]string, len(b.escalatedTokens))
	copy(out, b.escalatedTokens)
	return out
}

func (b *e2eBackend) getFailedReasons() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]string, len(b.failedReasons))
	copy(out, b.failedReasons)
	return out
}

// Verify e2eBackend satisfies the split worker interfaces at compile time.
var _ TaskLeaser = (*e2eBackend)(nil)
var _ executor.TaskSource = (*e2eBackend)(nil)
var _ executor.GateEvaluationRecorder = (*e2eBackend)(nil)
var _ WorkerLifecycle = (*e2eBackend)(nil)

// e2eEngine is a RuntimeEngine that returns a fixed StageOutput.
type e2eEngine struct {
	output gate.StageOutput
}

func (e *e2eEngine) Execute(_ context.Context, _ executor.TaskLease, _ *executor.Workspace) (gate.StageOutput, error) {
	return e.output, nil
}

// rejectingGateRunner always rejects with a violation.
type rejectingGateRunner struct{}

func (r *rejectingGateRunner) RunGates(_ context.Context, _ []string, _ gate.StageOutput) (*gate.RunResult, error) {
	return &gate.RunResult{
		Accepted: false,
		Violations: []gate.Violation{
			{Type: "correctness", Description: "output does not meet requirements", Severity: "critical"},
		},
		Results: []gate.GateResult{
			{
				Passed:   false,
				GateName: "quality-gate",
				Violations: []gate.Violation{
					{Type: "correctness", Description: "output does not meet requirements", Severity: "critical"},
				},
			},
		},
	}, nil
}

type crashingGateRunner struct{}

func (r *crashingGateRunner) RunGates(_ context.Context, _ []string, _ gate.StageOutput) (*gate.RunResult, error) {
	return nil, fmt.Errorf("writing to plugin stdin: %w", syscall.EPIPE)
}

func TestE2E_RemoteWorker_Success(t *testing.T) {
	spec, _ := json.Marshal(map[string]string{"title": "e2e-success-task"})

	backend := &e2eBackend{
		registerResp: coreworker.RegisterResponse{
			WorkerID:          "e2e-worker-1",
			Accepted:          true,
			HeartbeatInterval: 100 * time.Millisecond,
		},
		heartbeatResp: coreworker.HeartbeatResponse{OK: true},
		leases: []*executor.TaskLease{
			{Run: fixtureRun("e2e-lease-1", "1"), LeaseGeneration: "1",
				LeaseToken:     "e2e-lease-1",
				TaskID:         "e2e-task-1",
				TaskSpec:       spec,
				RequiredEngine: "test-engine",
				Contract: executor.TaskContract{
					ExecutionTimeout: 30 * time.Second,
					RevisionBudget:   1,
				},
			},
		},
		doneCh: make(chan struct{}),
	}

	engineOutput := gate.StageOutput{
		Stage: "execute",
		Data:  "task executed successfully",
	}

	factory := func(engineName string) (executor.RuntimeEngine, error) {
		if engineName != "test-engine" {
			t.Errorf("unexpected engine name: %s", engineName)
		}
		return &e2eEngine{output: engineOutput}, nil
	}

	identity := coreworker.WorkerIdentity{
		WorkerID:    "e2e-test-worker",
		Engines:     []string{"test-engine"},
		MaxParallel: 1,
		Version:     "1.0.0",
	}

	loop := newTestWorkerLoop(
		backend, backend, backend, factory,
		trackingTmpdirProvisioner(t), &noOpGateRunner{},
		identity, 1, 10*time.Millisecond, 50*time.Millisecond,
	)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- loop.Run(ctx)
	}()

	// Wait for the task to complete or timeout.
	select {
	case <-backend.doneCh:
		// Task completed, cancel the loop.
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for task completion")
	}

	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run returned error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Run did not return after cancel")
	}

	// Assert: Register was called.
	if backend.registerCalled.Load() < 1 {
		t.Error("Register was not called")
	}

	// Assert: LeaseTask was called (at least once for the task, once more returning ErrNoTasks).
	if leaseCount := backend.leaseIdx.Load(); leaseCount < 1 {
		t.Errorf("LeaseTask called %d times, want >= 1", leaseCount)
	}

	// Assert: AckTask was called with the correct token.
	acked := backend.getAcked()
	if len(acked) != 1 || acked[0] != "e2e-lease-1" {
		t.Errorf("acked = %v, want [e2e-lease-1]", acked)
	}

	// Assert: Complete was called with the correct token and success.
	completed := backend.getCompleted()
	if len(completed) != 1 || completed[0] != "e2e-lease-1" {
		t.Errorf("completed = %v, want [e2e-lease-1]", completed)
	}

	result := backend.getCompletedResult()
	if result == nil {
		t.Fatal("completed result is nil")
	}
	if !result.Success {
		t.Error("completed result.Success = false, want true")
	}

	// Assert: Fail was NOT called.
	if failed := backend.getFailed(); len(failed) != 0 {
		t.Errorf("Fail was called unexpectedly: %v", failed)
	}
}

func TestE2E_RemoteWorker_GateRejection(t *testing.T) {
	spec, _ := json.Marshal(map[string]string{"title": "e2e-rejection-task"})

	backend := &e2eBackend{
		registerResp: coreworker.RegisterResponse{
			WorkerID:          "e2e-worker-2",
			Accepted:          true,
			HeartbeatInterval: 100 * time.Millisecond,
		},
		heartbeatResp: coreworker.HeartbeatResponse{OK: true},
		leases: []*executor.TaskLease{
			{Run: fixtureRun("e2e-lease-reject", "1"), LeaseGeneration: "1",
				LeaseToken:     "e2e-lease-reject",
				TaskID:         "e2e-task-reject",
				TaskSpec:       spec,
				RequiredEngine: "test-engine",
				Contract: executor.TaskContract{
					ExecutionTimeout: 30 * time.Second,
					RevisionBudget:   1,
					GateNames:        []string{"quality-gate"},
				},
			},
		},
		doneCh: make(chan struct{}),
	}

	engineOutput := gate.StageOutput{
		Stage: "execute",
		Data:  "output that will be rejected",
	}

	factory := func(_ string) (executor.RuntimeEngine, error) {
		return &e2eEngine{output: engineOutput}, nil
	}

	identity := coreworker.WorkerIdentity{
		WorkerID:    "e2e-test-worker-reject",
		Engines:     []string{"test-engine"},
		MaxParallel: 1,
		Version:     "1.0.0",
	}

	loop := newTestWorkerLoop(
		backend, backend, backend, factory,
		trackingTmpdirProvisioner(t), &rejectingGateRunner{},
		identity, 1, 10*time.Millisecond, 50*time.Millisecond,
	)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- loop.Run(ctx)
	}()

	// Wait for escalation (signals done) or timeout.
	select {
	case <-backend.doneCh:
		// Escalation received, cancel the loop.
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for gate rejection escalation")
	}

	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run returned error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Run did not return after cancel")
	}

	// Assert: budget exhaustion selects Escalate without Fail.
	failed := backend.getFailed()
	if len(failed) != 0 {
		t.Errorf("Fail reports = %d, want zero: %v", len(failed), failed)
	}

	// Assert: Escalate was called.
	escalated := backend.getEscalated()
	if len(escalated) == 0 {
		t.Fatal("Escalate was not called, expected escalation after budget exhaustion")
	}
	if escalated[0] != "e2e-lease-reject" {
		t.Errorf("Escalate token = %s, want e2e-lease-reject", escalated[0])
	}

	// Assert: Complete was NOT called (task should not succeed).
	completed := backend.getCompleted()
	if len(completed) != 0 {
		t.Errorf("Complete was called unexpectedly: %v", completed)
	}
	if reports := len(failed) + len(completed) + len(escalated); reports != 1 || len(escalated) != 1 {
		t.Errorf("terminal reports = %d (Fail=%d Complete=%d Escalate=%d), want exactly one Escalate", reports, len(failed), len(completed), len(escalated))
	}
}

func TestE2E_RemoteWorker_PluginCrashFailsTask(t *testing.T) {
	spec, _ := json.Marshal(map[string]string{"title": "e2e-plugin-crash-task"})

	backend := &e2eBackend{
		registerResp: coreworker.RegisterResponse{
			WorkerID:          "e2e-worker-crash",
			Accepted:          true,
			HeartbeatInterval: 100 * time.Millisecond,
		},
		heartbeatResp: coreworker.HeartbeatResponse{OK: true},
		leases: []*executor.TaskLease{
			{Run: fixtureRun("e2e-lease-crash", "1"), LeaseGeneration: "1",
				LeaseToken:     "e2e-lease-crash",
				TaskID:         "e2e-task-crash",
				TaskSpec:       spec,
				RequiredEngine: "test-engine",
				Contract: executor.TaskContract{
					ExecutionTimeout: 30 * time.Second,
					RevisionBudget:   1,
					GateNames:        []string{"code_review"},
				},
			},
		},
		doneCh: make(chan struct{}),
	}

	factory := func(_ string) (executor.RuntimeEngine, error) {
		return &e2eEngine{
			output: gate.StageOutput{
				Stage: "execute",
				Data:  "output that triggers plugin crash during gate evaluation",
			},
		}, nil
	}

	identity := coreworker.WorkerIdentity{
		WorkerID:    "e2e-test-worker-crash",
		Engines:     []string{"test-engine"},
		MaxParallel: 1,
		Version:     "1.0.0",
	}

	loop := newTestWorkerLoop(
		backend, backend, backend, factory,
		trackingTmpdirProvisioner(t), &crashingGateRunner{},
		identity, 1, 10*time.Millisecond, 50*time.Millisecond,
	)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- loop.Run(ctx)
	}()

	select {
	case <-backend.doneCh:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for plugin crash failure")
	}

	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run returned error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Run did not return after cancel")
	}

	failed := backend.getFailed()
	if len(failed) != 1 || failed[0] != "e2e-lease-crash" {
		t.Fatalf("failed = %v, want [e2e-lease-crash]", failed)
	}

	reasons := backend.getFailedReasons()
	if len(reasons) != 1 {
		t.Fatalf("failed reasons = %v, want exactly 1", reasons)
	}
	if reasons[0] != "PLUGIN_CRASH: writing to plugin stdin: broken pipe" {
		t.Fatalf("unexpected fail reason: %q", reasons[0])
	}

	backend.mu.Lock()
	records := append([]executor.GateEvaluationRecord(nil), backend.gateEvaluations...)
	countsAtFail := append([]int(nil), backend.gateEvaluationCountsAtFail...)
	backend.mu.Unlock()
	if len(records) != 1 {
		t.Fatalf("gate evaluations = %v, want exactly one error row", records)
	}
	if len(countsAtFail) != 1 || countsAtFail[0] != 1 {
		t.Fatalf("gate evaluation counts at Fail = %v, want [1]", countsAtFail)
	}
	record := records[0]
	if record.Outcome != executor.GateEvaluationOutcomeError || record.Passed {
		t.Errorf("gate evaluation = %+v, want outcome=error and passed=false", record)
	}
	if record.ErrorClass != "evaluation_error" || record.Diagnostic != "writing to plugin stdin: broken pipe" {
		t.Errorf("gate evaluation class=%q diagnostic=%q, want evaluation_error and raw crash diagnostic", record.ErrorClass, record.Diagnostic)
	}
	if record.TaskID != "e2e-task-crash" {
		t.Errorf("gate evaluation task ID = %q, want e2e-task-crash", record.TaskID)
	}

	if completed := backend.getCompleted(); len(completed) != 0 {
		t.Fatalf("unexpected completion after plugin crash: %v", completed)
	}
}

func (b *e2eBackend) ResolveRunBinding(_ context.Context, binding executor.LeaseBinding) (executor.RunBinding, error) {
	if binding.ExecutionID != "resume-execution" || binding.TaskID != "resume-task-1" || b.savedRun.Validate() != nil || binding.Lease != b.savedRun.Lease {
		return executor.RunBinding{}, fmt.Errorf("fixture saved grant unavailable")
	}
	return b.savedRun, nil
}
