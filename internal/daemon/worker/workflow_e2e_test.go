package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	coreplugin "wefthq.dev/weft/core/plugin"
	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/testutil/fixture"
)

// wfE2EBackend extends e2eBackend with progress recording and a state signal.
// The embedded doneCh closes after a terminal outcome is recorded.
// workflowDoneCh reports the target state before terminal reporting, so it is
// not an acknowledgment of recorded completion.
type wfE2EBackend struct {
	auditRecords []executor.GateEvaluationRecord
	e2eBackend

	progressMu       sync.Mutex
	progressMessages []string

	// workflowDoneCh is closed when a progress message containing the
	// target state arrives; terminal reporting may still be pending.
	workflowDoneCh   chan struct{}
	workflowDoneOnce sync.Once
	targetState      string
}

func (b *wfE2EBackend) Progress(_ context.Context, _ string, _ int, msg string) error {
	b.progressMu.Lock()
	b.progressMessages = append(b.progressMessages, msg)
	b.progressMu.Unlock()

	if b.targetState == "" {
		return nil
	}

	var progress struct {
		WorkflowState string `json:"workflow_state"`
	}
	if err := json.Unmarshal([]byte(msg), &progress); err != nil {
		return nil
	}
	if progress.WorkflowState == b.targetState {
		b.workflowDoneOnce.Do(func() { close(b.workflowDoneCh) })
	}
	return nil
}

func (b *wfE2EBackend) getProgressMessages() []string {
	b.progressMu.Lock()
	defer b.progressMu.Unlock()
	out := make([]string, len(b.progressMessages))
	copy(out, b.progressMessages)
	return out
}

// countingEngine records how many times Execute is called.
type countingEngine struct {
	output gate.StageOutput
	calls  atomic.Int32
}

func (e *countingEngine) Execute(_ context.Context, _ executor.TaskLease, _ *executor.Workspace) (gate.StageOutput, error) {
	e.calls.Add(1)
	return e.output, nil
}

// countingGateRunner records gate invocations and accepts or rejects
// based on the accept field.
type countingGateRunner struct {
	accept bool
	calls  atomic.Int32

	mu        sync.Mutex
	gateNames []string
}

func (g *countingGateRunner) RunGates(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
	g.calls.Add(1)
	g.mu.Lock()
	g.gateNames = append(g.gateNames, names...)
	g.mu.Unlock()

	if g.accept {
		result := &gate.RunResult{Accepted: true}
		for _, name := range names {
			result.Merge(gate.GateResult{GateName: name, Passed: true})
		}
		return result, nil
	}
	return &gate.RunResult{
		Accepted: false,
		Violations: []gate.Violation{
			{Type: "correctness", Description: "rejected by test gate", Severity: "critical"},
		},
		Results: []gate.GateResult{
			{
				Passed:   false,
				GateName: strings.Join(names, ","),
				Violations: []gate.Violation{
					{Type: "correctness", Description: "rejected by test gate", Severity: "critical"},
				},
			},
		},
	}, nil
}

func (g *countingGateRunner) getGateNames() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make([]string, len(g.gateNames))
	copy(out, g.gateNames)
	return out
}

type taskSpecCaptureEngine struct {
	output gate.StageOutput

	mu    sync.Mutex
	specs []string
}

func (e *taskSpecCaptureEngine) Execute(_ context.Context, lease executor.TaskLease, _ *executor.Workspace) (gate.StageOutput, error) {
	e.mu.Lock()
	e.specs = append(e.specs, string(lease.TaskSpec))
	e.mu.Unlock()
	return e.output, nil
}

func (e *taskSpecCaptureEngine) snapshot() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]string, len(e.specs))
	copy(out, e.specs)
	return out
}

type scriptedGateRunner struct {
	mu      sync.Mutex
	results []*gate.RunResult
	calls   int
	names   []string
}

func (g *scriptedGateRunner) RunGates(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
	g.mu.Lock()
	defer g.mu.Unlock()

	g.names = append(g.names, names...)
	if g.calls >= len(g.results) {
		return nil, fmt.Errorf("unexpected gate call %d for %v", g.calls+1, names)
	}
	result := g.results[g.calls]
	g.calls++
	return result, nil
}

func (g *scriptedGateRunner) snapshot() (calls int, names []string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	names = append([]string(nil), g.names...)
	return g.calls, names
}

const customPipelineProcessYAML = `
process:
  name: narrative-pipeline
  version: "1.0"
  description: "Custom non-SDLC pipeline for workflow runner e2e coverage"

states:
  - name: queued
  - name: crafting
    executor_action: craft
    prompt_template: |
      Custom craft prompt for {task_id} in {project_name}.
  - name: review_pending
    retry_prompt: |
      Custom retry instructions for review_pending.
      Apply the AUTO_FIX items before retrying.
    escalation_state: operator_hold
  - name: operator_hold
    escalation_handler: pipeline_ops
  - name: shipped
    terminal: true
    terminal_kind: success
  - name: failed
    terminal: true
    terminal_kind: failure

initial: queued

transitions:
  - from: queued
    to: [crafting]
  - from: crafting
    to: [review_pending]
  - from: review_pending
    to: [shipped]
  - from: operator_hold
    to: [crafting]

gate_bindings:
  - transition: {from: review_pending, to: shipped}
    gate: quality_review
    auto: false

preconditions: []

gates:
  quality_review:
    deterministic: [static]
    stochastic: []
    dimensions:
      correctness: 1.0
    threshold: 1.0

hints:
  escalation_handler.pipeline_ops: >
    Pipeline ops decision required for task {task_id} in {project_name} at {worktree_path}.

params:
  claim_timeout: 0s
  max_attempts: 2
  poison_task_escalation: false
`

// TestE2E_WorkflowRunner_DraftToComplete verifies the full fixture
// delivery workflow: needs_draft -> draft_ready -> ready_for_assembly
// -> claimed -> assembling -> completed. The engine is called twice (draft
// and assembly), and two gates are evaluated (draft_review, quality_review).
func TestE2E_WorkflowRunner_DraftToComplete(t *testing.T) {
	spec, _ := json.Marshal(map[string]string{"title": "wf-draft-to-complete"})

	backend := &wfE2EBackend{
		e2eBackend: e2eBackend{
			registerResp: coreworker.RegisterResponse{
				WorkerID:          "wf-e2e-worker-1",
				Accepted:          true,
				HeartbeatInterval: 100 * time.Millisecond,
			},
			heartbeatResp: coreworker.HeartbeatResponse{OK: true},
			leases: []*executor.TaskLease{
				{Run: fixtureRun("wf-lease-1", "1"), LeaseGeneration: "1",
					LeaseToken:     "wf-lease-1",
					TaskID:         "wf-task-1",
					TaskSpec:       spec,
					RequiredEngine: "test-engine",
					Contract: executor.TaskContract{
						ExecutionTimeout: 30 * time.Second,
						RevisionBudget:   3,
					},
					Workflow: &executor.WorkflowSpec{
						ProcessName: fixture.DeliveryProcessName,
						ProcessYAML: string(fixture.DeliveryProcessYAML),
						StartState:  "needs_draft",
						TargetState: "completed",
					},
				},
			},
			doneCh: make(chan struct{}),
		},
		workflowDoneCh: make(chan struct{}),
		targetState:    "completed",
	}

	engine := &countingEngine{
		output: gate.StageOutput{Stage: "execute", Data: "workflow output"},
	}

	gates := &countingGateRunner{accept: true}

	factory := func(engineName string) (executor.RuntimeEngine, error) {
		if engineName != "test-engine" {
			t.Errorf("unexpected engine name: %s", engineName)
		}
		return engine, nil
	}

	identity := coreworker.WorkerIdentity{
		WorkerID:    "wf-e2e-test-worker",
		Engines:     []string{"test-engine"},
		MaxParallel: 1,
		Version:     "1.0.0",
	}

	loop := newTestWorkerLoop(
		backend, backend, backend, factory,
		trackingTmpdirProvisioner(t), gates,
		identity, 1, 10*time.Millisecond, 50*time.Millisecond,
	)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- loop.Run(ctx)
	}()

	// Wait for the recorded terminal outcome before cancelling the loop.
	select {
	case <-backend.doneCh:
		// The terminal outcome has been recorded.
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for workflow completion")
	}

	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run returned error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after cancel")
	}

	// Assert: progress messages show the state sequence.
	// Progress is reported both at the start and end of each state iteration,
	// so we check that key states appear somewhere in the ordered messages.
	progressMsgs := backend.getProgressMessages()
	if len(progressMsgs) < 4 {
		t.Fatalf("expected at least 4 progress messages, got %d: %v", len(progressMsgs), progressMsgs)
	}

	// Verify key states appear in order across all progress messages.
	expectedStates := []string{"needs_draft", "ready_for_assembly", "assembling", "completed"}
	msgIdx := 0
	for _, expected := range expectedStates {
		found := false
		for msgIdx < len(progressMsgs) {
			if strings.Contains(progressMsgs[msgIdx], expected) {
				found = true
				msgIdx++
				break
			}
			msgIdx++
		}
		if !found {
			t.Errorf("expected state %q not found in progress messages (searched from index): %v", expected, progressMsgs)
		}
	}

	// Assert: engine was called at least twice (design + implementation).
	engineCalls := engine.calls.Load()
	if engineCalls < 2 {
		t.Errorf("engine called %d times, want >= 2", engineCalls)
	}

	// Assert: gate runner was called at least twice (draft_review, quality_review).
	gateCalls := gates.calls.Load()
	if gateCalls < 2 {
		t.Errorf("gate runner called %d times, want >= 2", gateCalls)
	}

	// Assert: the gate names include draft_review and quality_review.
	gateNames := gates.getGateNames()
	hasDraftReview := false
	hasQualityReview := false
	for _, name := range gateNames {
		if name == "draft_review" {
			hasDraftReview = true
		}
		if name == "quality_review" {
			hasQualityReview = true
		}
	}
	if !hasDraftReview {
		t.Errorf("draft_review gate was not called; gate names: %v", gateNames)
	}
	if !hasQualityReview {
		t.Errorf("quality_review gate was not called; gate names: %v", gateNames)
	}

	completed := backend.getCompleted()
	if len(completed) != 1 || completed[0] != "wf-lease-1" {
		t.Fatalf("completed tokens = %v, want [wf-lease-1]", completed)
	}

	// Assert: Fail was NOT called.
	if failed := backend.getFailed(); len(failed) != 0 {
		t.Errorf("Fail was called unexpectedly: %v", failed)
	}

	// Assert: Escalate was NOT called.
	if escalated := backend.getEscalated(); len(escalated) != 0 {
		t.Errorf("Escalate was called unexpectedly: %v", escalated)
	}

	// Assert: the worker loop forwarded the configured identity to Register.
	backend.assertRegisteredIdentity(t, identity)
}

// TestE2E_WorkflowRunner_GateRejectionEscalation verifies that when gates
// always reject and the revision budget is exhausted, the workflow fails
// with escalation and does not complete.
func TestE2E_WorkflowRunner_GateRejectionEscalation(t *testing.T) {
	spec, _ := json.Marshal(map[string]string{"title": "wf-gate-rejection"})

	backend := &wfE2EBackend{
		e2eBackend: e2eBackend{
			registerResp: coreworker.RegisterResponse{
				WorkerID:          "wf-e2e-worker-2",
				Accepted:          true,
				HeartbeatInterval: 100 * time.Millisecond,
			},
			heartbeatResp: coreworker.HeartbeatResponse{OK: true},
			leases: []*executor.TaskLease{
				{Run: fixtureRun("wf-lease-reject", "1"), LeaseGeneration: "1",
					LeaseToken:     "wf-lease-reject",
					TaskID:         "wf-task-reject",
					TaskSpec:       spec,
					RequiredEngine: "test-engine",
					Contract: executor.TaskContract{
						ExecutionTimeout: 30 * time.Second,
						RevisionBudget:   1,
					},
					Workflow: &executor.WorkflowSpec{
						ProcessName: fixture.DeliveryProcessName,
						ProcessYAML: string(fixture.DeliveryProcessYAML),
						StartState:  "needs_draft",
						TargetState: "completed",
					},
				},
			},
			doneCh: make(chan struct{}),
		},
		workflowDoneCh: make(chan struct{}),
		// No targetState — we expect escalation, not completion.
	}

	engine := &countingEngine{
		output: gate.StageOutput{Stage: "execute", Data: "output that will be rejected"},
	}

	gates := &countingGateRunner{accept: false}

	factory := func(_ string) (executor.RuntimeEngine, error) {
		return engine, nil
	}

	identity := coreworker.WorkerIdentity{
		WorkerID:    "wf-e2e-test-worker-reject",
		Engines:     []string{"test-engine"},
		MaxParallel: 1,
		Version:     "1.0.0",
	}

	loop := newTestWorkerLoop(
		backend, backend, backend, factory,
		trackingTmpdirProvisioner(t), gates,
		identity, 1, 10*time.Millisecond, 50*time.Millisecond,
	)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- loop.Run(ctx)
	}()

	// Wait for escalation (e2eBackend.Escalate closes doneCh).
	select {
	case <-backend.doneCh:
		// Escalation received.
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for gate rejection escalation")
	}

	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run returned error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after cancel")
	}

	// Budget exhaustion should escalate without failing the task.
	failed := backend.getFailed()
	if len(failed) != 0 {
		t.Fatalf("unexpected failures: %v", failed)
	}

	// Assert: Escalate was called.
	escalated := backend.getEscalated()
	if len(escalated) == 0 {
		t.Fatal("Escalate was not called, expected escalation after budget exhaustion")
	}
	if escalated[0] != "wf-lease-reject" {
		t.Errorf("Escalate token = %s, want wf-lease-reject", escalated[0])
	}

	// Assert: Complete was NOT called.
	completed := backend.getCompleted()
	if len(completed) != 0 {
		t.Errorf("Complete was called unexpectedly: %v", completed)
	}

	// Assert: engine was called (at least the initial attempt + revision).
	engineCalls := engine.calls.Load()
	if engineCalls < 1 {
		t.Errorf("engine called %d times, want >= 1", engineCalls)
	}

	// Assert: gate runner was called (initial + revision attempts).
	gateCalls := gates.calls.Load()
	if gateCalls < 1 {
		t.Errorf("gate runner called %d times, want >= 1", gateCalls)
	}

	// Assert: the worker loop forwarded the configured identity to Register.
	backend.assertRegisteredIdentity(t, identity)
}

func TestE2E_WorkflowRunner_CustomProcessUsesInlinePromptsRetryAndTerminalState(t *testing.T) {
	t.Parallel()

	spec, _ := json.Marshal(map[string]string{"title": "custom-pipeline-success"})
	backend := &wfE2EBackend{
		e2eBackend: e2eBackend{
			registerResp: coreworker.RegisterResponse{
				WorkerID:          "wf-custom-worker",
				Accepted:          true,
				HeartbeatInterval: 100 * time.Millisecond,
			},
			heartbeatResp: coreworker.HeartbeatResponse{OK: true},
			leases: []*executor.TaskLease{
				{Run: fixtureRun("wf-custom-lease", "1"), LeaseGeneration: "1",
					LeaseToken:     "wf-custom-lease",
					TaskID:         "wf-custom-task",
					TaskSpec:       spec,
					RequiredEngine: "test-engine",
					Contract: executor.TaskContract{
						ExecutionTimeout: 30 * time.Second,
						RevisionBudget:   2,
					},
					Workflow: &executor.WorkflowSpec{
						ProcessYAML: customPipelineProcessYAML,
						StartState:  "queued",
					},
				},
			},
			doneCh: make(chan struct{}),
		},
		workflowDoneCh: make(chan struct{}),
		targetState:    "shipped",
	}

	engine := &taskSpecCaptureEngine{
		output: gate.StageOutput{Stage: "craft", Data: "custom output"},
	}
	gates := &scriptedGateRunner{
		results: []*gate.RunResult{
			{
				Accepted: false,
				Violations: []gate.Violation{
					{
						Type:        "correctness",
						Description: "normalize the payload shape",
						Severity:    "high",
					},
				},
				Annotations: []any{fixture.RetryDirective{RetryLabel: "auto_fix"}},
				Results: []gate.GateResult{
					{
						GateName: "quality_review",
						Passed:   false,
						Violations: []gate.Violation{
							{
								Type:        "correctness",
								Description: "normalize the payload shape",
								Severity:    "high",
							},
						},
						Annotations: []any{fixture.RetryDirective{RetryLabel: "auto_fix"}},
					},
				},
			},
			{
				Accepted: true,
				Results: []gate.GateResult{
					{GateName: "quality_review", Passed: true},
				},
			},
		},
	}

	identity := coreworker.WorkerIdentity{
		WorkerID:    "wf-custom-worker",
		Engines:     []string{"test-engine"},
		MaxParallel: 1,
		Version:     "1.0.0",
	}

	loop := newTestWorkerLoop(
		backend,
		backend,
		backend,
		func(string) (executor.RuntimeEngine, error) { return engine, nil },
		trackingTmpdirProvisioner(t),
		gates,
		identity,
		1, 10*time.Millisecond, 50*time.Millisecond,
	)
	loop.SetRetryPolicyProvider(fixture.NewRetryPolicy())

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- loop.Run(ctx)
	}()

	// State progress precedes Complete; wait for the recorded outcome.
	select {
	case <-backend.doneCh:
	case <-time.After(20 * time.Second):
		t.Fatal("timed out waiting for custom workflow completion")
	}

	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run returned error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after cancel")
	}

	if failed := backend.getFailed(); len(failed) != 0 {
		t.Fatalf("unexpected failures: %v", failed)
	}
	if escalated := backend.getEscalated(); len(escalated) != 0 {
		t.Fatalf("unexpected escalations: %v", escalated)
	}
	completed := backend.getCompleted()
	if len(completed) != 1 || completed[0] != "wf-custom-lease" {
		t.Fatalf("completed tokens = %v, want [wf-custom-lease]", completed)
	}

	specs := engine.snapshot()
	if len(specs) != 2 {
		t.Fatalf("engine specs = %d, want 2 attempts", len(specs))
	}
	if !strings.Contains(specs[0], "Custom craft prompt for wf-custom-task") {
		t.Fatalf("first attempt missing custom prompt template: %q", specs[0])
	}
	if strings.Contains(specs[0], "{project_name}") {
		t.Fatalf("first attempt left project_name uninterpolated: %q", specs[0])
	}
	if !strings.Contains(specs[1], "Custom retry instructions for review_pending.") {
		t.Fatalf("second attempt missing process-defined retry prompt: %q", specs[1])
	}
	if !strings.Contains(specs[1], "normalize the payload shape") {
		t.Fatalf("second attempt missing gate findings: %q", specs[1])
	}

	gateCalls, gateNames := gates.snapshot()
	if gateCalls != 2 {
		t.Fatalf("gate calls = %d, want 2", gateCalls)
	}
	for _, name := range gateNames {
		if name != "quality_review" {
			t.Fatalf("gate names = %v, want only quality_review", gateNames)
		}
	}

	progress := strings.Join(backend.getProgressMessages(), "\n")
	for _, state := range []string{"queued", "crafting", "shipped"} {
		if !strings.Contains(progress, state) {
			t.Fatalf("progress missing %q: %s", state, progress)
		}
	}

	// Assert: the worker loop forwarded the configured identity to Register.
	backend.assertRegisteredIdentity(t, identity)
}

func TestE2E_WorkflowRunner_CustomProcessUsesInlineEscalationHandler(t *testing.T) {
	t.Parallel()

	spec, _ := json.Marshal(map[string]string{"title": "custom-pipeline-escalate"})
	backend := &wfE2EBackend{
		e2eBackend: e2eBackend{
			registerResp: coreworker.RegisterResponse{
				WorkerID:          "wf-custom-escalate-worker",
				Accepted:          true,
				HeartbeatInterval: 100 * time.Millisecond,
			},
			heartbeatResp: coreworker.HeartbeatResponse{OK: true},
			leases: []*executor.TaskLease{
				{Run: fixtureRun("wf-custom-escalate-lease", "1"), LeaseGeneration: "1",
					LeaseToken:     "wf-custom-escalate-lease",
					TaskID:         "wf-custom-escalate-task",
					TaskSpec:       spec,
					RequiredEngine: "test-engine",
					Contract: executor.TaskContract{
						ExecutionTimeout: 30 * time.Second,
						RevisionBudget:   2,
					},
					Workflow: &executor.WorkflowSpec{
						ProcessYAML: customPipelineProcessYAML,
						StartState:  "queued",
					},
				},
			},
			doneCh: make(chan struct{}),
		},
		workflowDoneCh: make(chan struct{}),
	}

	engine := &taskSpecCaptureEngine{
		output: gate.StageOutput{Stage: "craft", Data: "custom output"},
	}
	humanDecisionDirective := fixture.RetryDirective{Escalate: true}
	gates := &scriptedGateRunner{
		results: []*gate.RunResult{
			{
				Accepted: false,
				Violations: []gate.Violation{
					{
						Type:        "scope",
						Description: "choose the downstream publishing target",
						Severity:    "high",
					},
				},
				Annotations: []any{humanDecisionDirective},
				Results: []gate.GateResult{
					{
						GateName: "quality_review",
						Passed:   false,
						Violations: []gate.Violation{
							{
								Type:        "scope",
								Description: "choose the downstream publishing target",
								Severity:    "high",
							},
						},
						Annotations: []any{humanDecisionDirective},
					},
				},
			},
		},
	}

	identity := coreworker.WorkerIdentity{
		WorkerID:    "wf-custom-escalate-worker",
		Engines:     []string{"test-engine"},
		MaxParallel: 1,
		Version:     "1.0.0",
	}

	loop := newTestWorkerLoop(
		backend,
		backend,
		backend,
		func(string) (executor.RuntimeEngine, error) { return engine, nil },
		trackingTmpdirProvisioner(t),
		gates,
		identity,
		1, 10*time.Millisecond, 50*time.Millisecond,
	)
	loop.SetRetryPolicyProvider(fixture.NewRetryPolicy())

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- loop.Run(executor.WithDiagnosticSanitizer(ctx, func(s string) string { return s }))
	}()

	select {
	case <-backend.doneCh:
	case <-time.After(20 * time.Second):
		t.Fatal("timed out waiting for custom workflow escalation")
	}

	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run returned error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after cancel")
	}

	if completed := backend.getCompleted(); len(completed) != 0 {
		t.Fatalf("unexpected completion: %v", completed)
	}
	if failed := backend.getFailed(); len(failed) != 0 {
		t.Fatalf("unexpected failures: %v", failed)
	}

	escalated := backend.getEscalated()
	if len(escalated) != 1 || escalated[0] != "wf-custom-escalate-lease" {
		t.Fatalf("escalated tokens = %v, want [wf-custom-escalate-lease]", escalated)
	}

	backend.mu.Lock()
	events := append([]executor.EscalationEvent(nil), backend.escalatedEvents...)
	backend.mu.Unlock()
	if len(events) != 1 {
		t.Fatalf("escalation events = %d, want 1", len(events))
	}
	evt := events[0]
	if evt.Reason != executor.EscalationReasonHumanReviewRequest {
		t.Fatalf("escalation reason = %q, want %s", evt.Reason, executor.EscalationReasonHumanReviewRequest)
	}
	if evt.Metadata["workflow_state"] != "operator_hold" {
		t.Fatalf("workflow_state = %q, want operator_hold", evt.Metadata["workflow_state"])
	}
	if evt.Metadata["escalation_handler"] != "pipeline_ops" {
		t.Fatalf("escalation_handler = %q, want pipeline_ops", evt.Metadata["escalation_handler"])
	}
	if strings.Contains(evt.Question, "Pipeline ops decision required") || !strings.Contains(evt.Question, "quality_review") || !strings.Contains(evt.Question, "choose the downstream publishing target") {
		t.Fatalf("unexpected human question: %q", evt.Question)
	}
	if len(evt.Options) == 0 {
		t.Fatal("expected escalation options for human review request")
	}

	// Assert: the worker loop forwarded the configured identity to Register.
	backend.assertRegisteredIdentity(t, identity)
}

func TestE2E_WorkflowRunner_EscalatesOnPluginCrash(t *testing.T) {
	spec, _ := json.Marshal(map[string]string{"title": "wf-plugin-crash"})

	base := &wfE2EBackend{
		e2eBackend: e2eBackend{
			registerResp: coreworker.RegisterResponse{
				WorkerID:          "wf-e2e-worker-crash",
				Accepted:          true,
				HeartbeatInterval: 100 * time.Millisecond,
			},
			heartbeatResp: coreworker.HeartbeatResponse{OK: true},
			leases: []*executor.TaskLease{
				{Run: fixtureRun("wf-crash-lease-1", "1"), LeaseGeneration: "1",
					LeaseToken:     "wf-crash-lease-1",
					TaskID:         "wf-crash-task-1",
					TaskSpec:       spec,
					RequiredEngine: "test-engine",
					Contract: executor.TaskContract{
						ExecutionTimeout: 30 * time.Second,
						RevisionBudget:   3,
					},
					Workflow: &executor.WorkflowSpec{
						ProcessName: fixture.DeliveryProcessName,
						ProcessYAML: string(fixture.DeliveryProcessYAML),
						StartState:  "needs_draft",
						TargetState: "completed",
					},
				},
			},
			doneCh: make(chan struct{}),
		},
		workflowDoneCh: make(chan struct{}),
	}

	backend := &auditWfE2EBackend{wfE2EBackend: base}

	engine := &countingEngine{
		output: gate.StageOutput{Stage: "execute", Data: "workflow output"},
	}

	gates := &wfMockGateRunner{fn: func(_ context.Context, _ []string, _ gate.StageOutput) (*gate.RunResult, error) {
		return nil, &coreplugin.ProtocolError{
			Code:    "PLUGIN_CRASHED",
			Message: "plugin process exited unexpectedly",
		}
	}}

	factory := func(engineName string) (executor.RuntimeEngine, error) {
		if engineName != "test-engine" {
			t.Errorf("unexpected engine name: %s", engineName)
		}
		return engine, nil
	}

	identity := coreworker.WorkerIdentity{
		WorkerID:    "wf-e2e-test-worker",
		Engines:     []string{"test-engine"},
		MaxParallel: 1,
		Version:     "1.0.0",
	}

	loop := newTestWorkerLoop(
		backend, backend, backend, factory,
		trackingTmpdirProvisioner(t), gates,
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
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for workflow escalation")
	}

	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run returned error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after cancel")
	}

	if failed := backend.getFailed(); len(failed) != 0 {
		t.Fatalf("unexpected failures: %v", failed)
	}
	if escalated := backend.getEscalated(); len(escalated) != 1 || escalated[0] != "wf-crash-lease-1" {
		t.Fatalf("escalated tokens = %v", escalated)
	}
	if len(backend.records) != 1 || backend.records[0].Outcome != "unavailable" || backend.records[0].PolicyAction != "escalate" || backend.records[0].UnavailableReason != "plugin_disconnected" {
		t.Fatalf("records = %+v", backend.records)
	}
	if len(backend.escalatedEvents) != 1 || backend.escalatedEvents[0].Reason != "GATE_UNAVAILABLE" {
		t.Fatalf("events = %+v", backend.escalatedEvents)
	}

	if completed := backend.getCompleted(); len(completed) != 0 {
		t.Fatalf("unexpected completion after plugin crash: %v", completed)
	}

	// Assert: the worker loop forwarded the configured identity to Register.
	backend.assertRegisteredIdentity(t, identity)
}

func (b *wfE2EBackend) RecordGateEvaluation(_ context.Context, record executor.GateEvaluationRecord) error {
	b.progressMu.Lock()
	defer b.progressMu.Unlock()
	b.auditRecords = append(b.auditRecords, record)
	return nil
}
