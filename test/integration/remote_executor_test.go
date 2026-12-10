package integration

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

// --- In-memory TaskSource for integration tests ---

type memTaskSource struct {
	mu              sync.Mutex
	acked           bool
	completed       bool
	failed          bool
	escalated       bool
	failReason      string
	lastResult      *executor.RunResult
	lastEscalation  *executor.EscalationEvent
	terminalReports int
	progressLog     []progressEntry
}

// recordingMemTaskSource adds audit acknowledgment to successful runtime fixtures.
type recordingMemTaskSource struct {
	memTaskSource
	gateRecords []executor.GateEvaluationRecord
}

func (m *recordingMemTaskSource) RecordGateEvaluation(_ context.Context, record executor.GateEvaluationRecord) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.gateRecords = append(m.gateRecords, record)
	return nil
}

func (m *recordingMemTaskSource) assertGateOutcomes(t *testing.T, outcomes ...string) {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.gateRecords) != len(outcomes) {
		t.Fatalf("gate audit rows = %d, want %d", len(m.gateRecords), len(outcomes))
	}
	for i, outcome := range outcomes {
		if m.gateRecords[i].Outcome != outcome || m.gateRecords[i].Passed != (outcome == executor.GateEvaluationOutcomePassed) {
			t.Errorf("gate audit row %d = %+v, want %s", i, m.gateRecords[i], outcome)
		}
	}
}

type progressEntry struct {
	percentage int
	message    string
}

func (m *memTaskSource) AckTask(_ context.Context, _ string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.acked = true
	return nil
}

func (m *memTaskSource) Progress(_ context.Context, _ string, percentage int, message string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.progressLog = append(m.progressLog, progressEntry{percentage: percentage, message: message})
	return nil
}

func (m *memTaskSource) Complete(_ context.Context, _ string, result executor.RunResult) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.terminalReports++
	m.completed = true
	m.lastResult = &result
	return nil
}

func (m *memTaskSource) Fail(_ context.Context, _ string, reason string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.terminalReports++
	m.failed = true
	m.failReason = reason
	return nil
}

func (m *memTaskSource) Escalate(_ context.Context, _ string, event executor.EscalationEvent) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.terminalReports++
	m.escalated = true
	m.lastEscalation = &event
	return nil
}

// --- Mock engine that produces output ---

type integrationEngine struct {
	mu        sync.Mutex
	callCount int
	// outputs is a sequence of outputs to return on successive calls.
	// If callCount exceeds len(outputs), the last output is reused.
	outputs []gate.StageOutput
}

func (e *integrationEngine) Execute(_ context.Context, lease executor.TaskLease, ws *executor.Workspace) (gate.StageOutput, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	idx := e.callCount
	e.callCount++

	// callCount proves execution without an incidental write in the checkout.
	if idx < len(e.outputs) {
		return e.outputs[idx], nil
	}
	return e.outputs[len(e.outputs)-1], nil
}

// --- Mock gate runner that returns a sequence of results ---

type integrationGateRunner struct {
	mu      sync.Mutex
	callIdx int
	results []gate.RunResult
}

func (g *integrationGateRunner) RunGates(_ context.Context, _ []string, _ gate.StageOutput) (*gate.RunResult, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	idx := g.callIdx
	g.callIdx++
	if idx < len(g.results) {
		r := g.results[idx]
		return &r, nil
	}
	// Default: accept
	return &gate.RunResult{Accepted: true}, nil
}

// --- Integration tests ---

func TestRemoteExecutorLocalE2E(t *testing.T) {
	t.Run("happy_path_full_lifecycle", func(t *testing.T) {
		// This test exercises the full lifecycle:
		// register -> lease -> provision (real tmpdir) -> execute -> gate -> complete -> cleanup

		ctx := context.Background()

		// 1. Create a real tmpdir provisioner
		provisioner := executor.NewTmpdirProvisioner()

		// 2. Create an engine that writes a file into the workspace
		engine := &integrationEngine{
			outputs: []gate.StageOutput{
				{Stage: "execute", Data: "integration test output v1"},
			},
		}

		// 3. Create a gate runner that approves on first attempt
		gateRunner := &integrationGateRunner{
			results: []gate.RunResult{
				{
					Accepted: true,
					Results: []gate.GateResult{
						{GateName: "structural", Passed: true},
						{GateName: "behavioral", Passed: true},
					},
				},
			},
		}

		// 4. Create in-memory task source
		taskSource := &recordingMemTaskSource{}

		// 5. Build lease
		lease := executor.TaskLease{
			LeaseToken: "integ-token-001",
			TaskID:     "integ-task-001",
			TaskSpec:   json.RawMessage(`{"title":"integration test task","description":"prove full lifecycle"}`),
			Contract: executor.TaskContract{
				ExecutionTimeout: 5 * time.Minute,
				RevisionBudget:   2,
				GateNames:        []string{"structural", "behavioral"},
				WorkspaceMode:    "tmpdir",
			},
			LeaseTimeout: 10 * time.Minute,
		}

		// 6. Build and run the runtime with metrics
		collector := executor.NewInMemoryCollector()
		rt := executor.NewRunnerRuntime(lease, provisioner, engine, gateRunner, taskSource)
		rt.WithMetrics(collector)

		// Track transitions
		var transitions []executor.RunnerState
		rt.OnTransition(func(from, to executor.RunnerState) {
			transitions = append(transitions, to)
		})

		err := rt.Run(ctx)
		if err != nil {
			t.Fatalf("Run returned error: %v", err)
		}
		taskSource.assertGateOutcomes(t, executor.GateEvaluationOutcomePassed)

		// --- Verify full lifecycle ---

		// Task was acknowledged
		if !taskSource.acked {
			t.Fatal("expected task to be acknowledged")
		}

		// Task completed successfully
		if !taskSource.completed {
			t.Fatal("expected task to be completed")
		}
		if taskSource.lastResult == nil {
			t.Fatal("expected non-nil result")
		}
		if !taskSource.lastResult.Success {
			t.Fatal("expected successful result")
		}
		if taskSource.lastResult.RevisionCount != 0 {
			t.Fatalf("expected 0 revisions, got %d", taskSource.lastResult.RevisionCount)
		}

		// No failure or escalation
		if taskSource.failed {
			t.Fatalf("unexpected failure: %s", taskSource.failReason)
		}
		if taskSource.escalated {
			t.Fatal("unexpected escalation")
		}

		// Engine was called exactly once
		engine.mu.Lock()
		engineCalls := engine.callCount
		engine.mu.Unlock()
		if engineCalls != 1 {
			t.Fatalf("expected 1 engine call, got %d", engineCalls)
		}

		// Gate history has 1 entry
		history := rt.GateHistory()
		if len(history) != 1 {
			t.Fatalf("expected 1 gate history entry, got %d", len(history))
		}
		if !history[0].Accepted {
			t.Fatal("gate should have accepted")
		}

		// Metrics recorded
		agg, err := collector.Aggregate(ctx)
		if err != nil {
			t.Fatalf("aggregate error: %v", err)
		}
		if agg.TotalEvaluations != 2 {
			t.Fatalf("expected 2 metric evaluations (structural + behavioral), got %d", agg.TotalEvaluations)
		}

		// Transitions follow expected sequence
		expected := []executor.RunnerState{
			executor.StateProvision,
			executor.StateExecute,
			executor.StateGate,
			executor.StateAccept,
			executor.StateReport,
			executor.StateCleanup,
		}
		if len(transitions) != len(expected) {
			t.Fatalf("expected %d transitions, got %d: %v", len(expected), len(transitions), transitions)
		}
		for i, want := range expected {
			if transitions[i] != want {
				t.Fatalf("transition[%d]: expected %q, got %q", i, want, transitions[i])
			}
		}

		// Final state is cleanup
		if rt.State() != executor.StateCleanup {
			t.Fatalf("expected final state %q, got %q", executor.StateCleanup, rt.State())
		}

		// Workspace was cleaned up (tmpdir should be removed)
		// The runtime calls Cleanup which removes the directory.
		// We verify via VerifyTeardown — but we need to capture the workspace dir first.
		// Since the provisioner is real, we rely on the runtime's cleanup path.
		// The runtime internally cleans up, so we verify the result duration is positive.
		if taskSource.lastResult.Duration <= 0 {
			t.Fatal("expected positive duration in result")
		}
	})

	t.Run("rejection_then_accept_on_revision", func(t *testing.T) {
		// This test verifies the rejection path:
		// execute -> gate rejects -> revision -> gate accepts on second attempt

		ctx := context.Background()

		rejectionViolations := []gate.Violation{
			{Type: "correctness", Description: "missing nil check", Severity: "critical"},
			{Type: "completeness", Description: "no error test", Severity: "high"},
		}

		// Real tmpdir provisioner
		provisioner := executor.NewTmpdirProvisioner()

		// Engine produces different output on each call
		engine := &integrationEngine{
			outputs: []gate.StageOutput{
				{Stage: "execute", Data: "initial output v1"},
				{Stage: "execute", Data: "revised output v2"},
			},
		}

		// Gate runner: reject first, accept second
		gateRunner := &integrationGateRunner{
			results: []gate.RunResult{
				{
					Accepted:   false,
					Violations: rejectionViolations,
					Results: []gate.GateResult{
						{GateName: "structural", Passed: true},
						{GateName: "behavioral", Passed: false, Violations: rejectionViolations},
					},
				},
				{
					Accepted: true,
					Results: []gate.GateResult{
						{GateName: "structural", Passed: true},
						{GateName: "behavioral", Passed: true},
					},
				},
			},
		}

		taskSource := &recordingMemTaskSource{}

		lease := executor.TaskLease{
			LeaseToken: "integ-token-002",
			TaskID:     "integ-task-002",
			TaskSpec:   json.RawMessage(`{"title":"revision test task"}`),
			Contract: executor.TaskContract{
				ExecutionTimeout: 5 * time.Minute,
				RevisionBudget:   3,
				GateNames:        []string{"structural", "behavioral"},
				WorkspaceMode:    "tmpdir",
			},
			LeaseTimeout: 10 * time.Minute,
		}

		collector := executor.NewInMemoryCollector()
		rt := executor.NewRunnerRuntime(lease, provisioner, engine, gateRunner, taskSource)
		rt.WithMetrics(collector)

		var transitions []executor.RunnerState
		rt.OnTransition(func(from, to executor.RunnerState) {
			transitions = append(transitions, to)
		})

		err := rt.Run(ctx)
		if err != nil {
			t.Fatalf("Run returned error: %v", err)
		}
		taskSource.assertGateOutcomes(t, executor.GateEvaluationOutcomeRejected, executor.GateEvaluationOutcomePassed)

		// Task completed successfully after revision
		if !taskSource.completed {
			t.Fatal("expected task to be completed")
		}
		if !taskSource.lastResult.Success {
			t.Fatal("expected successful result")
		}

		// Exactly 1 revision
		if taskSource.lastResult.RevisionCount != 1 {
			t.Fatalf("expected 1 revision, got %d", taskSource.lastResult.RevisionCount)
		}

		// Engine was called twice (initial + revision)
		engine.mu.Lock()
		engineCalls := engine.callCount
		engine.mu.Unlock()
		if engineCalls != 2 {
			t.Fatalf("expected 2 engine calls, got %d", engineCalls)
		}

		// Gate history has 2 entries: reject then accept
		history := rt.GateHistory()
		if len(history) != 2 {
			t.Fatalf("expected 2 gate history entries, got %d", len(history))
		}
		if history[0].Accepted {
			t.Fatal("first gate run should have been rejected")
		}
		if !history[1].Accepted {
			t.Fatal("second gate run should have been accepted")
		}

		// Progress was logged between attempts
		taskSource.mu.Lock()
		progressCount := len(taskSource.progressLog)
		taskSource.mu.Unlock()
		if progressCount < 1 {
			t.Fatal("expected at least 1 progress log entry between revision attempts")
		}

		// No escalation on eventual success
		if taskSource.escalated {
			t.Fatal("should not escalate when task eventually succeeds")
		}

		// Metrics recorded for both gate evaluations
		agg, err := collector.Aggregate(ctx)
		if err != nil {
			t.Fatalf("aggregate error: %v", err)
		}
		// 2 gate results per evaluation x 2 evaluations = 4
		if agg.TotalEvaluations != 4 {
			t.Fatalf("expected 4 metric evaluations, got %d", agg.TotalEvaluations)
		}

		// Transitions: provision, execute, gate, execute(retry), gate, accept, report, cleanup
		expected := []executor.RunnerState{
			executor.StateProvision,
			executor.StateExecute,
			executor.StateGate,
			executor.StateExecute,
			executor.StateGate,
			executor.StateAccept,
			executor.StateReport,
			executor.StateCleanup,
		}
		if len(transitions) != len(expected) {
			t.Fatalf("expected %d transitions, got %d: %v", len(expected), len(transitions), transitions)
		}
		for i, want := range expected {
			if transitions[i] != want {
				t.Fatalf("transition[%d]: expected %q, got %q", i, want, transitions[i])
			}
		}

		// Metrics disposition is APPROVED
		if taskSource.lastResult.Metrics.Disposition != "APPROVED" {
			t.Fatalf("expected disposition APPROVED, got %q", taskSource.lastResult.Metrics.Disposition)
		}
	})

	t.Run("workspace_cleanup_verified", func(t *testing.T) {
		// This test captures the workspace directory before cleanup and verifies
		// it is actually removed from disk after the runtime completes.

		ctx := context.Background()

		// We use a wrapping provisioner that records the workspace path
		realProvisioner := executor.NewTmpdirProvisioner()
		trackingProv := &trackingProvisioner{inner: realProvisioner}

		engine := &integrationEngine{
			outputs: []gate.StageOutput{
				{Stage: "execute", Data: "cleanup test output"},
			},
		}

		gateRunner := &integrationGateRunner{
			results: []gate.RunResult{{Accepted: true}},
		}

		taskSource := &recordingMemTaskSource{}

		lease := executor.TaskLease{
			LeaseToken: "integ-token-003",
			TaskID:     "integ-task-003",
			TaskSpec:   json.RawMessage(`{"title":"cleanup test"}`),
			Contract: executor.TaskContract{
				ExecutionTimeout: 5 * time.Minute,
				RevisionBudget:   0,
				GateNames:        []string{"structural"},
				WorkspaceMode:    "tmpdir",
			},
			LeaseTimeout: 10 * time.Minute,
		}

		rt := executor.NewRunnerRuntime(lease, trackingProv, engine, gateRunner, taskSource)

		err := rt.Run(ctx)
		if err != nil {
			t.Fatalf("Run returned error: %v", err)
		}
		taskSource.assertGateOutcomes(t, executor.GateEvaluationOutcomePassed)

		if !taskSource.completed {
			t.Fatal("expected task to be completed")
		}

		// Verify workspace directory was created then cleaned up
		trackingProv.mu.Lock()
		wsDir := trackingProv.lastWorkspaceDir
		trackingProv.mu.Unlock()

		if wsDir == "" {
			t.Fatal("expected tracking provisioner to have recorded a workspace directory")
		}

		// Use VerifyTeardown to confirm the directory is gone
		if err := executor.VerifyTeardown(wsDir); err != nil {
			t.Fatalf("workspace not cleaned up: %v", err)
		}
	})

	t.Run("budget_exhausted_with_escalation", func(t *testing.T) {
		// Verifies that when all gate attempts reject, the task escalates with
		// BUDGET_EXHAUSTED as its sole terminal report.

		ctx := context.Background()

		provisioner := executor.NewTmpdirProvisioner()

		engine := &integrationEngine{
			outputs: []gate.StageOutput{
				{Stage: "execute", Data: "attempt 1"},
				{Stage: "execute", Data: "attempt 2"},
			},
		}

		// Budget of 1: initial + 1 revision = 2 gate evaluations, both reject
		gateRunner := &integrationGateRunner{
			results: []gate.RunResult{
				{
					Accepted:   false,
					Violations: []gate.Violation{{Type: "correctness", Description: "still broken"}},
					Results: []gate.GateResult{
						{GateName: "quality", Passed: false, Violations: []gate.Violation{{Type: "correctness", Description: "still broken"}}},
					},
				},
				{
					Accepted:   false,
					Violations: []gate.Violation{{Type: "correctness", Description: "not fixed"}},
					Results: []gate.GateResult{
						{GateName: "quality", Passed: false, Violations: []gate.Violation{{Type: "correctness", Description: "not fixed"}}},
					},
				},
			},
		}

		taskSource := &recordingMemTaskSource{}

		lease := executor.TaskLease{
			LeaseToken: "integ-token-004",
			TaskID:     "integ-task-004",
			TaskSpec:   json.RawMessage(`{"title":"budget exhaustion test"}`),
			Contract: executor.TaskContract{
				ExecutionTimeout: 5 * time.Minute,
				RevisionBudget:   1,
				GateNames:        []string{"quality"},
				WorkspaceMode:    "tmpdir",
			},
			LeaseTimeout: 10 * time.Minute,
		}

		rt := executor.NewRunnerRuntime(lease, provisioner, engine, gateRunner, taskSource)

		var transitions []executor.RunnerState
		rt.OnTransition(func(from, to executor.RunnerState) {
			transitions = append(transitions, to)
		})

		err := rt.Run(ctx)
		var handled *executor.HandledRunError
		if !errors.As(err, &handled) || handled.Reason != "BUDGET_EXHAUSTED" {
			t.Fatalf("Run outcome = %v, want HandledRunError reason BUDGET_EXHAUSTED", err)
		}
		taskSource.assertGateOutcomes(t, executor.GateEvaluationOutcomeRejected, executor.GateEvaluationOutcomeRejected)

		// Budget exhaustion selects Escalate without Fail.
		if taskSource.failed {
			t.Error("Fail was called, want zero Fail reports")
		}
		if taskSource.terminalReports != 1 {
			t.Errorf("terminal reports = %d, want exactly one Escalate", taskSource.terminalReports)
		}

		// Task was NOT completed
		if taskSource.completed {
			t.Fatal("task should not be completed after budget exhaustion")
		}

		// Escalation event was sent
		if !taskSource.escalated {
			t.Fatal("expected escalation event")
		}
		esc := taskSource.lastEscalation
		worktreePath := esc.Metadata["worktree_path"]
		if worktreePath == "" {
			t.Fatal("expected non-empty worktree_path in escalation metadata")
		}
		t.Cleanup(func() {
			if err := os.RemoveAll(worktreePath); err != nil {
				t.Errorf("remove preserved workspace: %v", err)
			}
		})
		info, err := os.Stat(worktreePath)
		if err != nil {
			t.Fatalf("escalation workspace must exist after Run returns: %v", err)
		}
		if !info.IsDir() {
			t.Fatalf("escalation workspace %q is not a directory", worktreePath)
		}
		if esc.Reason != "BUDGET_EXHAUSTED" {
			t.Fatalf("expected BUDGET_EXHAUSTED reason, got %q", esc.Reason)
		}
		if esc.TaskID != "integ-task-004" {
			t.Fatalf("expected task ID integ-task-004, got %q", esc.TaskID)
		}
		if esc.RevisionBudget != 1 {
			t.Fatalf("expected revision budget 1, got %d", esc.RevisionBudget)
		}

		// Gate history in escalation covers all attempts
		if len(esc.GateHistory) != 2 {
			t.Fatalf("expected 2 gate attempts in escalation, got %d", len(esc.GateHistory))
		}

		// Transitions include StateReject
		hasReject := false
		for _, s := range transitions {
			if s == executor.StateReject {
				hasReject = true
			}
		}
		if !hasReject {
			t.Fatalf("expected StateReject in transitions: %v", transitions)
		}

		// Accepted escalation preserves the workspace and ends at Report.
		if rt.State() != executor.StateReport {
			t.Fatalf("expected final state %q, got %q", executor.StateReport, rt.State())
		}
	})
}

// trackingProvisioner wraps a real Provisioner and records the workspace
// directory for post-test verification.
type trackingProvisioner struct {
	inner            executor.Provisioner
	mu               sync.Mutex
	lastWorkspaceDir string
}

func (p *trackingProvisioner) Provision(ctx context.Context, opts executor.ProvisionOpts) (*executor.Workspace, error) {
	ws, err := p.inner.Provision(ctx, opts)
	if err != nil {
		return nil, err
	}
	p.mu.Lock()
	p.lastWorkspaceDir = ws.RootDir
	p.mu.Unlock()
	return ws, nil
}

func (p *trackingProvisioner) Cleanup(ctx context.Context, ws *executor.Workspace) error {
	return p.inner.Cleanup(ctx, ws)
}
