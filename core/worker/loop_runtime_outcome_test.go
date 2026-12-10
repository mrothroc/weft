package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

// The worker's terminal log is the operator-facing statement about a run. A
// handled contract timeout marks the task failed and then returns an error, so
// the log must never say "task completed" for it. These tests drive the real
// WorkerLoop.runTask because that is the function that emitted the wrong line.

// workerBlockingEngine blocks until the attempt context (built by RunnerRuntime
// from the lease contract's ExecutionTimeout) expires. core/executor's
// blockingEngine is unexported and lives in another package's test binary, so
// the worker tests carry their own.
type workerBlockingEngine struct{}

func (w *workerBlockingEngine) Execute(ctx context.Context, _ executor.TaskLease, _ *executor.Workspace) (gate.StageOutput, error) {
	<-ctx.Done()
	return gate.StageOutput{}, ctx.Err()
}

// workerStubEngine completes immediately with a stage output.
type workerStubEngine struct{}

func (w *workerStubEngine) Execute(context.Context, executor.TaskLease, *executor.Workspace) (gate.StageOutput, error) {
	return gate.StageOutput{Stage: "execute", Data: "output"}, nil
}

// workerStubProvisioner provisions a throwaway workspace and records cleanup.
type workerStubProvisioner struct {
	mu        sync.Mutex
	cleanedUp bool
}

func (p *workerStubProvisioner) Provision(_ context.Context, opts executor.ProvisionOpts) (*executor.Workspace, error) {
	return &executor.Workspace{
		ID:      "ws-test",
		RootDir: "/tmp/worker-test-workspace",
		Mode:    executor.WorkspaceMode("test"),
		TaskID:  opts.TaskID,
	}, nil
}

func (p *workerStubProvisioner) Cleanup(context.Context, *executor.Workspace) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.cleanedUp = true
	return nil
}

// workerStubReporter records the terminal TaskSource calls.
type workerStubReporter struct {
	mu            sync.Mutex
	completeCalls []string
	failCalls     []string
	failReasons   []string
}

func (r *workerStubReporter) AckTask(context.Context, string) error { return nil }

func (r *workerStubReporter) Progress(context.Context, string, int, string) error { return nil }

func (r *workerStubReporter) Complete(_ context.Context, leaseToken string, _ executor.RunResult) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.completeCalls = append(r.completeCalls, leaseToken)
	return nil
}

func (r *workerStubReporter) Fail(_ context.Context, leaseToken, reason string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.failCalls = append(r.failCalls, leaseToken)
	r.failReasons = append(r.failReasons, reason)
	return nil
}

func (r *workerStubReporter) Escalate(context.Context, string, executor.EscalationEvent) error {
	return nil
}

// workerAcceptingGateRunner accepts every gate, so the runtime reaches the
// success path.
type workerAcceptingGateRunner struct{}

func (workerAcceptingGateRunner) RunGates(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
	result := &gate.RunResult{Accepted: true}
	for _, name := range names {
		result.Merge(gate.GateResult{GateName: name, Passed: true})
	}
	return result, nil
}

// captureWorkerLogs redirects the default logger and returns the buffer.
func captureWorkerLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &buf
}

// newOutcomeLoop builds a WorkerLoop with a fixed engine and provisioner and
// the given reporter/identity. The engine factory ignores the engine name.
func newOutcomeLoop(t *testing.T, engine executor.RuntimeEngine, reporter executor.TaskSource, provisioner executor.Provisioner) *WorkerLoop {
	t.Helper()
	return newTestWorkerLoop(
		nil, // leaser: runTask is called directly
		reporter,
		nil, // lifecycle
		func(string) (executor.RuntimeEngine, error) { return engine, nil },
		provisioner,
		workerAcceptingGateRunner{},
		WorkerIdentity{WorkerID: "worker-timeout-test"},
		1,
		0,
		0,
	)
}

func timeoutLease(t *testing.T, leaseToken string) *executor.TaskLease {
	t.Helper()
	spec, err := json.Marshal(map[string]string{"task_id": leaseToken})
	if err != nil {
		t.Fatalf("marshal task spec: %v", err)
	}
	return &executor.TaskLease{Run: fixtureRun(leaseToken, "1"), LeaseGeneration: "1", LeaseTimeout: time.Minute,
		LeaseToken:     leaseToken,
		TaskID:         leaseToken,
		TaskSpec:       spec,
		RequiredEngine: "test",
		Contract: executor.TaskContract{
			ExecutionTimeout: 20 * time.Millisecond,
			RevisionBudget:   1,
		},
	}
}

// TestWorkerLoop_ExecutionTimeoutIsNotLoggedAsCompletion is the AC1 regression
// guard at the layer that produced the incident: a contract timeout must not
// emit "task completed", and must emit a distinct terminal line instead.
func TestWorkerLoop_ExecutionTimeoutIsNotLoggedAsCompletion(t *testing.T) {
	logs := captureWorkerLogs(t)

	reporter := &workerStubReporter{}
	provisioner := &workerStubProvisioner{}
	wl := newOutcomeLoop(t, &workerBlockingEngine{}, reporter, provisioner)

	if err := wl.runTask(context.Background(), timeoutLease(t, "lease-timeout-1")); !errors.Is(err, executor.ErrExecutionTimeout) {
		t.Fatalf("timeout outcome: %v", err)
	}

	out := logs.String()
	if strings.Contains(out, "task completed") {
		t.Fatalf("a contract timeout must not be logged as a completion; logs:\n%s", out)
	}
	if !strings.Contains(out, "task execution timed out") {
		t.Fatalf("expected a distinct timeout terminal line; logs:\n%s", out)
	}
	if !strings.Contains(out, "reason=EXECUTION_TIMEOUT") {
		t.Fatalf("expected the timeout line to name the reason; logs:\n%s", out)
	}
	if strings.Contains(out, "runtime error") {
		t.Fatalf("a contract timeout must take the timeout arm, not the generic error arm; logs:\n%s", out)
	}

	// The durable record must still agree: the task is failed, never completed.
	reporter.mu.Lock()
	defer reporter.mu.Unlock()
	if len(reporter.completeCalls) != 0 {
		t.Fatalf("a timed-out attempt must never be reported Complete, got %v", reporter.completeCalls)
	}
	if len(reporter.failCalls) != 1 || reporter.failReasons[0] != "EXECUTION_TIMEOUT" {
		t.Fatalf("expected exactly one Fail with reason EXECUTION_TIMEOUT, got calls=%v reasons=%v",
			reporter.failCalls, reporter.failReasons)
	}
	if !provisioner.cleanedUp {
		t.Fatal("expected provisioner cleanup to run after the timeout")
	}
}

// TestWorkerLoop_SuccessStillLogsCompletion is the positive control: the fix
// must not turn every run into a timeout.
func TestWorkerLoop_SuccessStillLogsCompletion(t *testing.T) {
	logs := captureWorkerLogs(t)

	reporter := &workerStubReporter{}
	wl := newOutcomeLoop(t, &workerStubEngine{}, &workerRecordingReporter{workerStubReporter: reporter}, &workerStubProvisioner{})

	lease := timeoutLease(t, "lease-success-1")
	lease.Contract.ExecutionTimeout = 0 // uncapped: the stub engine returns immediately

	if err := wl.runTask(context.Background(), lease); err != nil {
		t.Fatal(err)
	}

	out := logs.String()
	if !strings.Contains(out, "task completed") {
		t.Fatalf("expected a successful run to log completion; logs:\n%s", out)
	}
	if strings.Contains(out, "task execution timed out") {
		t.Fatalf("a successful run must not report a timeout; logs:\n%s", out)
	}

	reporter.mu.Lock()
	defer reporter.mu.Unlock()
	if len(reporter.completeCalls) != 1 {
		t.Fatalf("expected exactly one Complete call, got %v", reporter.completeCalls)
	}
	if len(reporter.failCalls) != 0 {
		t.Fatalf("expected no Fail calls on the success path, got %v", reporter.failCalls)
	}
}

// TestWorkerLoop_CancelledAdmissionLogsRevocation pins the third arm so a
// future change cannot fold a generic refusal into either of the other two.
func TestWorkerLoop_CancelledAdmissionLogsRevocation(t *testing.T) {
	logs := captureWorkerLogs(t)

	reporter := &workerStubReporter{}
	wl := newOutcomeLoop(t, &workerBlockingEngine{}, reporter, &workerStubProvisioner{})

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // caller cancellation, not a contract cap

	if err := wl.runTask(ctx, timeoutLease(t, "lease-cancelled-1")); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel outcome: %v", err)
	}

	out := logs.String()
	if !strings.Contains(out, "worker lease revoked") {
		t.Fatalf("expected caller cancellation revocation; logs:\n%s", out)
	}
	if strings.Contains(out, "task completed") || strings.Contains(out, "task execution timed out") {
		t.Fatalf("caller cancellation must not be labelled a completion or a timeout; logs:\n%s", out)
	}
}

func TestWorkflowIneligibleFailureReasons(t *testing.T) {
	for _, tc := range []struct {
		name   string
		cause  error
		prefix string
	}{{"malformed", malformedAuditError(), "WORKFLOW_FAILED: "}, {"raw_crash", syscall.EPIPE, "PLUGIN_CRASH: "}} {
		t.Run(tc.name, func(t *testing.T) {
			b := &auditRecoveryBackend{claim: "owner"}
			w, lease, _, _, _ := auditLoop(t, false, b, b, "error", tc.cause)
			_ = w.runTask(context.Background(), lease)
			if len(b.reasons) != 1 || !strings.HasPrefix(b.reasons[0], tc.prefix) || len(b.escalateCalls) != 0 {
				t.Fatalf("reasons=%v escalation=%v", b.reasons, b.escalateCalls)
			}
		})
	}
}

type workerRecordingReporter struct {
	*workerStubReporter
	records []executor.GateEvaluationRecord
}

func (r *workerRecordingReporter) RecordGateEvaluation(_ context.Context, record executor.GateEvaluationRecord) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.records = append(r.records, record)
	return nil
}
