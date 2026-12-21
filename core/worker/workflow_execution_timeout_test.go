package worker

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

// executionTimeoutEngine blocks until its attempt context is done, so it can only
// ever be stopped by a deadline the runner imposes on the attempt itself.
type executionTimeoutEngine struct {
	mu        sync.Mutex
	deadlines []time.Time
}

func (e *executionTimeoutEngine) Execute(ctx context.Context, _ executor.TaskLease, _ *executor.Workspace) (gate.StageOutput, error) {
	e.record(ctx)
	<-ctx.Done()
	return gate.StageOutput{}, ctx.Err()
}

func (e *executionTimeoutEngine) record(ctx context.Context) {
	deadline, _ := ctx.Deadline()
	e.mu.Lock()
	defer e.mu.Unlock()
	e.deadlines = append(e.deadlines, deadline)
}

func (e *executionTimeoutEngine) recordedDeadlines() []time.Time {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]time.Time{}, e.deadlines...)
}

// executionTimeoutSuccessEngine records the deadline it was given (and the
// instant it started, via onStart) and returns immediately, so the workflow can
// complete.
type executionTimeoutSuccessEngine struct {
	executionTimeoutEngine
	onStart func()
	calls   int
}

func (e *executionTimeoutSuccessEngine) Execute(ctx context.Context, _ executor.TaskLease, _ *executor.Workspace) (gate.StageOutput, error) {
	e.record(ctx)
	if e.onStart != nil {
		e.onStart()
	}
	e.mu.Lock()
	e.calls++
	e.mu.Unlock()
	return gate.StageOutput{Stage: "execute", Data: "output"}, nil
}

// executionTimeoutBackend records Fail reasons and can refuse the Fail report so
// the runner must preserve the workspace instead of cleaning up. It embeds
// wfMockBackend, which is what satisfies the WorkflowStateReporter extension
// RunWorkflow requires; workerStubReporter does not implement it.
type executionTimeoutBackend struct {
	wfMockBackend
	failReasons []string
	failErr     error
}

func (b *executionTimeoutBackend) Fail(_ context.Context, leaseToken, reason string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.failCalls = append(b.failCalls, leaseToken)
	b.failReasons = append(b.failReasons, reason)
	return b.failErr
}

// Gated: one work state whose only exit carries a gate. The engine must be
// bounded per attempt, before any gate can run.
const executionTimeoutGatedProcessYAML = `
process:
  name: execution-timeout-gated
states:
  - name: work
    executor_action: implement
  - name: done
    terminal: true
    terminal_kind: success
initial: work
transitions:
  - from: work
    to: [done]
gate_bindings:
  - transition: {from: work, to: done}
    gate: inspect
    auto: false
gates:
  inspect:
    deterministic: []
    stochastic: []
    dimensions: {}
    threshold: 1.0
`

// Ungated: the work state's only exit carries no gate, exercising the separate
// engine execution on the no-downstream-gate path.
const executionTimeoutUngatedProcessYAML = `
process:
  name: execution-timeout-ungated
states:
  - name: work
    executor_action: implement
  - name: done
    terminal: true
    terminal_kind: success
initial: work
transitions:
  - from: work
    to: [done]
`

// Two work states in sequence, so a whole-workflow deadline would be shared
// between two distinct engine executions.
const executionTimeoutTwoWorkStatesProcessYAML = `
process:
  name: execution-timeout-two-work-states
states:
  - name: first
    executor_action: implement
  - name: second
    executor_action: implement
  - name: done
    terminal: true
    terminal_kind: success
initial: first
transitions:
  - from: first
    to: [second]
  - from: second
    to: [done]
`

func executionTimeoutLease(processYAML, processName, startState, targetState string) executor.TaskLease {
	lease := newTestLease(processName, startState, targetState)
	lease.TaskID = "execution-timeout-task"
	lease.LeaseToken = "execution-timeout-token"
	lease.Workflow.ProcessName = processName
	lease.Workflow.ProcessYAML = processYAML
	return lease
}

func executionTimeoutRunner(reporter executor.TaskSource, engine executor.RuntimeEngine, prov executor.Provisioner, gr *wfMockGateRunner) *WorkflowRunner {
	factory := func(string) (executor.RuntimeEngine, error) { return engine, nil }
	return NewWorkflowRunner(reporter, factory, prov, gr)
}

func executionTimeoutGateRunner() *wfMockGateRunner {
	return &wfMockGateRunner{fn: func(_ context.Context, gateNames []string, _ gate.StageOutput) (*gate.RunResult, error) {
		return approveResult(gateNames[0]), nil
	}}
}

// executionTimeoutParent bounds the whole test. The run itself is expected to be
// stopped by the CONTRACT cap (tens of milliseconds); this coarser parent exists
// only so that the red phase — where no contract deadline is applied yet — fails
// fast on the parent's coarse deadline instead of hanging on a never-terminating
// engine. It is far above the 20ms contract cap and far below test patience.
func executionTimeoutParent(t *testing.T) (context.Context, context.CancelFunc) {
	t.Helper()
	return context.WithTimeout(context.Background(), 2*time.Second)
}

func assertNoCompletion(t *testing.T, backend *executionTimeoutBackend) {
	t.Helper()
	backend.mu.Lock()
	defer backend.mu.Unlock()
	if len(backend.completeCalls) != 0 {
		t.Fatalf("a contract execution timeout must never be reported Complete, got %v", backend.completeCalls)
	}
}

func assertExecutionTimeoutFail(t *testing.T, backend *executionTimeoutBackend) {
	t.Helper()
	backend.mu.Lock()
	defer backend.mu.Unlock()
	if len(backend.failCalls) != 1 {
		t.Fatalf("expected exactly one Fail for a contract execution timeout, got calls=%v", backend.failCalls)
	}
	if backend.failReasons[0] != executor.ExecutionTimeoutReason {
		t.Fatalf("expected Fail reason %q, got %q", executor.ExecutionTimeoutReason, backend.failReasons[0])
	}
}

func TestWorkflowRunnerExecutionTimeoutReportsFail(t *testing.T) {
	ctx, cancel := executionTimeoutParent(t)
	defer cancel()

	backend := &executionTimeoutBackend{}
	prov := &workerStubProvisioner{}
	engine := &executionTimeoutEngine{}
	runner := executionTimeoutRunner(backend, engine, prov, executionTimeoutGateRunner())

	lease := executionTimeoutLease(executionTimeoutGatedProcessYAML, "execution-timeout-gated", "work", "done")
	lease.Contract.ExecutionTimeout = 20 * time.Millisecond

	err := runner.RunWorkflow(ctx, &lease)
	if err == nil {
		t.Fatal("expected a non-nil outcome for a timed-out engine execution; got nil, which a caller cannot distinguish from success")
	}
	if !errors.Is(err, executor.ErrExecutionTimeout) {
		t.Fatalf("expected errors.Is(err, executor.ErrExecutionTimeout), got %v", err)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a contract execution timeout must not unwrap to context.DeadlineExceeded, got %v", err)
	}
	assertExecutionTimeoutFail(t, backend)
	assertNoCompletion(t, backend)
	if !prov.cleanedUp {
		t.Fatal("expected provisioner cleanup to run after an accepted timeout report")
	}
}

func TestWorkflowRunnerExecutionTimeoutUngatedWorkStateReportsFail(t *testing.T) {
	ctx, cancel := executionTimeoutParent(t)
	defer cancel()

	backend := &executionTimeoutBackend{}
	prov := &workerStubProvisioner{}
	engine := &executionTimeoutEngine{}
	runner := executionTimeoutRunner(backend, engine, prov, executionTimeoutGateRunner())

	lease := executionTimeoutLease(executionTimeoutUngatedProcessYAML, "execution-timeout-ungated", "work", "done")
	lease.Contract.ExecutionTimeout = 20 * time.Millisecond

	err := runner.RunWorkflow(ctx, &lease)
	if !errors.Is(err, executor.ErrExecutionTimeout) {
		t.Fatalf("expected the ungated work-state path to report errors.Is(err, executor.ErrExecutionTimeout), got %v", err)
	}
	assertExecutionTimeoutFail(t, backend)
	assertNoCompletion(t, backend)
	if !prov.cleanedUp {
		t.Fatal("expected provisioner cleanup to run after an accepted timeout report")
	}
}

func TestWorkflowRunnerExecutionTimeoutRefusedFailReport(t *testing.T) {
	ctx, cancel := executionTimeoutParent(t)
	defer cancel()

	backend := &executionTimeoutBackend{failErr: errors.New("fail submission refused")}
	prov := &workerStubProvisioner{}
	engine := &executionTimeoutEngine{}
	runner := executionTimeoutRunner(backend, engine, prov, executionTimeoutGateRunner())

	lease := executionTimeoutLease(executionTimeoutGatedProcessYAML, "execution-timeout-gated", "work", "done")
	lease.Contract.ExecutionTimeout = 20 * time.Millisecond

	err := runner.RunWorkflow(ctx, &lease)
	var refusal *executor.TerminalReportError
	if !errors.As(err, &refusal) {
		t.Fatalf("expected *executor.TerminalReportError for a refused timeout Fail, got %v", err)
	}
	if refusal.Report != executor.TerminalReportFail {
		t.Fatalf("expected refused report kind %q, got %q", executor.TerminalReportFail, refusal.Report)
	}
	assertNoCompletion(t, backend)
	if prov.cleanedUp {
		t.Fatal("a refused terminal report must preserve the workspace; cleanup ran anyway")
	}
}

// TestWorkflowRunnerExecutionTimeoutIsPerExecutionNotWholeWorkflow proves each
// engine execution gets a FRESH contract deadline rather than one deadline for
// the whole run: two work states, and the second call's deadline must be later
// than the first's, each within (cap-slack, cap] of that call's own start.
func TestWorkflowRunnerExecutionTimeoutIsPerExecutionNotWholeWorkflow(t *testing.T) {
	ctx, cancel := executionTimeoutParent(t)
	defer cancel()
	// RunWorkflow itself is handed a context with NO deadline of its own: a
	// per-execution cap cannot be inferred from the parent, only from the contract.
	runCtx := context.WithoutCancel(ctx)

	const contractCap = 5 * time.Second
	const slack = 2 * time.Second

	backend := &executionTimeoutBackend{}
	prov := &workerStubProvisioner{}
	engine := &executionTimeoutSuccessEngine{}
	runner := executionTimeoutRunner(backend, engine, prov, executionTimeoutGateRunner())

	lease := executionTimeoutLease(executionTimeoutTwoWorkStatesProcessYAML, "execution-timeout-two-work-states", "first", "done")
	lease.Contract.ExecutionTimeout = contractCap

	starts := make([]time.Time, 0, 2)
	engine.onStart = func() { starts = append(starts, time.Now()) }

	if err := runner.RunWorkflow(runCtx, &lease); err != nil {
		t.Fatalf("RunWorkflow returned error: %v", err)
	}

	deadlines := engine.recordedDeadlines()
	if len(deadlines) != 2 {
		t.Fatalf("expected two engine executions, got %d", len(deadlines))
	}
	for i, d := range deadlines {
		if d.IsZero() {
			t.Fatalf("engine execution %d saw no deadline; the contract cap was not applied", i)
		}
		since := d.Sub(starts[i])
		if since > contractCap || since <= contractCap-slack {
			t.Fatalf("engine execution %d deadline is %s after its start; want within (%s, %s] of the cap", i, since, contractCap-slack, contractCap)
		}
	}
	if !deadlines[1].After(deadlines[0]) {
		t.Fatalf("expected a fresh deadline for the second execution; got %s then %s (a whole-workflow deadline would be shared)",
			deadlines[0], deadlines[1])
	}

	backend.mu.Lock()
	defer backend.mu.Unlock()
	if len(backend.completeCalls) != 1 {
		t.Fatalf("expected exactly one Complete for the control run, got %v", backend.completeCalls)
	}
}

func TestWorkflowRunnerExecutionTimeoutZeroIsUncapped(t *testing.T) {
	// No deadline anywhere: the engine is non-blocking, and the point of this
	// control is that execution_timeout == 0 adds no deadline of its own.
	ctx := context.Background()

	backend := &executionTimeoutBackend{}
	prov := &workerStubProvisioner{}
	engine := &executionTimeoutSuccessEngine{}
	runner := executionTimeoutRunner(backend, engine, prov, executionTimeoutGateRunner())

	lease := executionTimeoutLease(executionTimeoutUngatedProcessYAML, "execution-timeout-ungated", "work", "done")
	lease.Contract.ExecutionTimeout = 0

	if err := runner.RunWorkflow(ctx, &lease); err != nil {
		t.Fatalf("RunWorkflow returned error: %v", err)
	}

	deadlines := engine.recordedDeadlines()
	if len(deadlines) == 0 {
		t.Fatal("expected at least one engine execution")
	}
	for i, d := range deadlines {
		if !d.IsZero() {
			t.Fatalf("engine execution %d saw a deadline %s although execution_timeout is 0; the cap must be opt-in", i, d)
		}
	}

	backend.mu.Lock()
	defer backend.mu.Unlock()
	if len(backend.completeCalls) != 1 {
		t.Fatalf("expected exactly one Complete, got %v", backend.completeCalls)
	}
	if len(backend.failCalls) != 0 {
		t.Fatalf("expected no Fail, got %v", backend.failReasons)
	}
}

// internalDeadlineWorkflowEngine fails immediately with its OWN deadline error;
// the contract cap never fired, so the runner must not report EXECUTION_TIMEOUT.
type internalDeadlineWorkflowEngine struct{}

func (internalDeadlineWorkflowEngine) Execute(context.Context, executor.TaskLease, *executor.Workspace) (gate.StageOutput, error) {
	return gate.StageOutput{}, fmt.Errorf("engine upstream call: %w", context.DeadlineExceeded)
}

func TestWorkflowRunnerExecutionTimeoutIgnoresEngineInternalDeadline(t *testing.T) {
	for _, tc := range []struct {
		name, yaml, process string
		cap                 time.Duration
	}{
		{"gated, cap unset", executionTimeoutGatedProcessYAML, "execution-timeout-gated", 0},
		{"gated, cap set", executionTimeoutGatedProcessYAML, "execution-timeout-gated", time.Hour},
		{"ungated, cap unset", executionTimeoutUngatedProcessYAML, "execution-timeout-ungated", 0},
		{"ungated, cap set", executionTimeoutUngatedProcessYAML, "execution-timeout-ungated", time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			backend := &executionTimeoutBackend{}
			runner := executionTimeoutRunner(backend, internalDeadlineWorkflowEngine{}, &workerStubProvisioner{}, executionTimeoutGateRunner())
			lease := executionTimeoutLease(tc.yaml, tc.process, "work", "done")
			lease.Contract.ExecutionTimeout = tc.cap

			err := runner.RunWorkflow(context.Background(), &lease)
			if err == nil {
				t.Fatal("expected the engine failure to surface")
			}
			if errors.Is(err, executor.ErrExecutionTimeout) {
				t.Fatalf("an engine-internal deadline was classified as a contract execution timeout: %v", err)
			}
			backend.mu.Lock()
			defer backend.mu.Unlock()
			for _, reason := range backend.failReasons {
				if reason == executor.ExecutionTimeoutReason {
					t.Fatalf("an engine-internal deadline was reported as Fail %q", executor.ExecutionTimeoutReason)
				}
			}
		})
	}
}

func TestWorkflowRunDeadlineDuringGate(t *testing.T) {
	backend := &executionTimeoutBackend{}
	engine := &executionTimeoutSuccessEngine{}
	ctx, cancel := executor.WithRunTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	deadline, _ := ctx.Deadline()
	calls := 0
	gates := &wfMockGateRunner{fn: func(ctx context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
		calls++
		if d, ok := ctx.Deadline(); !ok || !d.Equal(deadline) {
			t.Fatalf("gate deadline %v want %v", d, deadline)
		}
		if calls == 1 {
			return rejectResult(names[0], "revise"), nil
		}
		<-ctx.Done()
		return approveResult(names[0]), nil
	}}
	runner := executionTimeoutRunner(backend, engine, &workerStubProvisioner{}, gates)
	lease := executionTimeoutLease(executionTimeoutGatedProcessYAML, "execution-timeout-gated", "work", "done")
	lease.Contract.ExecutionTimeout = time.Minute
	err := runner.RunWorkflow(ctx, &lease)
	var handled *executor.HandledRunError
	if !errors.As(err, &handled) || handled.Reason != executor.RunTimeoutReason || len(backend.failReasons) != 1 || backend.failReasons[0] != executor.RunTimeoutReason || calls != 2 {
		t.Fatalf("gate calls %d reports %v outcome %v", calls, backend.failReasons, err)
	}
	assertNoCompletion(t, backend)
	if got := engine.recordedDeadlines(); len(got) != 2 || !got[0].Equal(deadline) || !got[1].Equal(deadline) {
		t.Fatalf("engine deadlines %v want %v", got, deadline)
	}
}
