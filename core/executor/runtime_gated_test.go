package executor

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/gate"
)

// --- Revision-aware engine stub ---

// revisionAwareStubEngine implements RuntimeEngine. The runtime always retries
// via Execute, so this stub returns initialOutput on the first call and
// revisedOutput on subsequent Execute calls while capturing each TaskSpec.
type revisionAwareStubEngine struct {
	initialOutput gate.StageOutput
	revisedOutput gate.StageOutput
	executeErr    error

	callCount int
	taskSpecs []json.RawMessage
}

func (e *revisionAwareStubEngine) Execute(_ context.Context, lease TaskLease, _ *Workspace) (gate.StageOutput, error) {
	e.callCount++
	specCopy := make(json.RawMessage, len(lease.TaskSpec))
	copy(specCopy, lease.TaskSpec)
	e.taskSpecs = append(e.taskSpecs, specCopy)
	if e.executeErr != nil {
		return gate.StageOutput{}, e.executeErr
	}
	if e.callCount == 1 {
		return e.initialOutput, nil
	}
	return e.revisedOutput, nil
}

// TestRunnerGatedExecution verifies the full gated execution flow:
//
//  1. Execute produces initial output
//  2. Gate rejects with findings
//  3. Findings are fed back via revision info injected into TaskSpec
//  4. Engine produces revised output
//  5. Gate accepts the revised output
//  6. MetricsCollector records both gate evaluations
//  7. Final RunResult reflects 1 revision and APPROVED disposition
func TestRunnerGatedExecution(t *testing.T) {
	t.Run("execute_reject_revise_accept", func(t *testing.T) {
		rejectionViolations := []gate.Violation{
			{Type: "correctness", Description: "missing nil check on line 42", Severity: "critical"},
			{Type: "completeness", Description: "no test for error path", Severity: "high"},
		}

		eng := &revisionAwareStubEngine{
			initialOutput: gate.StageOutput{Stage: "execute", Data: "initial code v1"},
			revisedOutput: gate.StageOutput{Stage: "execute", Data: "revised code v2"},
		}

		gr := &stubGateRunner{results: []gate.RunResult{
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
		}}

		ts := &optionRecordingTaskSource{}
		collector := NewInMemoryCollector()

		lease := newTestLease()
		lease.Contract.RevisionBudget = 2
		rt := NewRunnerRuntime(lease, &stubProvisioner{}, eng, gr, ts)
		rt.WithMetrics(collector)

		var transitions []RunnerState
		rt.OnTransition(func(from, to RunnerState) {
			transitions = append(transitions, to)
		})

		err := rt.Run(context.Background())
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		// 1. Final state is Cleanup (terminal).
		if rt.State() != StateCleanup {
			t.Fatalf("expected final state %q, got %q", StateCleanup, rt.State())
		}

		// 2. Task completed successfully.
		if !ts.completed {
			t.Fatal("expected task to be completed")
		}
		if ts.lastResult == nil {
			t.Fatal("expected non-nil result")
		}
		if !ts.lastResult.Success {
			t.Fatal("expected successful result")
		}

		// 3. Exactly 1 revision.
		if ts.lastResult.RevisionCount != 1 {
			t.Fatalf("expected 1 revision, got %d", ts.lastResult.RevisionCount)
		}

		// 4. Engine was called exactly 2 times (initial + revision).
		if eng.callCount != 2 {
			t.Fatalf("expected 2 engine calls, got %d", eng.callCount)
		}

		// 5. Retry still uses Execute; revision info is injected into TaskSpec.
		if len(eng.taskSpecs) != 2 {
			t.Fatalf("expected 2 captured task specs, got %d", len(eng.taskSpecs))
		}
		var revisedSpec map[string]any
		if err := json.Unmarshal(eng.taskSpecs[1], &revisedSpec); err == nil {
			revision, ok := revisedSpec["revision"].(map[string]any)
			if !ok {
				t.Fatal("expected revision object in retried task spec")
			}
			if attempt, ok := revision["attempt"].(float64); !ok || int(attempt) != 1 {
				t.Fatalf("expected revision attempt 1, got %#v", revision["attempt"])
			}
			findings, ok := revision["findings"].([]any)
			if !ok || len(findings) != len(rejectionViolations) {
				t.Fatalf("expected %d revision findings, got %#v", len(rejectionViolations), revision["findings"])
			}
			for i, raw := range findings {
				finding, _ := raw.(map[string]any)
				if finding["message"] != rejectionViolations[i].Description {
					t.Fatalf("finding[%d]: expected %q, got %#v", i, rejectionViolations[i].Description, finding["message"])
				}
			}
			if summary, ok := revision["prior_output_summary"].(string); !ok || !strings.Contains(summary, "initial code v1") {
				t.Fatalf("expected prior_output_summary to include initial output, got %#v", revision["prior_output_summary"])
			}
		} else {
			specStr := string(eng.taskSpecs[1])
			if !strings.Contains(specStr, "REVISION") || !strings.Contains(specStr, "missing nil check on line 42") {
				t.Fatal("expected revision context (JSON or text preamble) in retried task spec")
			}
		}

		// 6. Gate history has 2 entries (reject + accept).
		history := rt.GateHistory()
		if len(history) != 2 {
			t.Fatalf("expected 2 gate history entries, got %d", len(history))
		}
		if history[0].Accepted {
			t.Fatal("first gate run should be rejected")
		}
		if !history[1].Accepted {
			t.Fatal("second gate run should be accepted")
		}

		// 7. MetricsCollector recorded gate results from both evaluations.
		agg, err := collector.Aggregate(context.Background())
		if err != nil {
			t.Fatalf("aggregate error: %v", err)
		}
		// 2 gate results per evaluation x 2 evaluations = 4 total
		if agg.TotalEvaluations != 4 {
			t.Fatalf("expected 4 total metric evaluations, got %d", agg.TotalEvaluations)
		}

		// 8. Metrics in RunResult are populated.
		if ts.lastResult.Metrics.GateEvaluations != 2 {
			t.Fatalf("expected 2 gate evaluations in metrics, got %d", ts.lastResult.Metrics.GateEvaluations)
		}
		if ts.lastResult.Metrics.Disposition != "APPROVED" {
			t.Fatalf("expected disposition APPROVED, got %q", ts.lastResult.Metrics.Disposition)
		}
		if ts.lastResult.Metrics.FindingsCount != 2 {
			t.Fatalf("expected 2 findings count in metrics, got %d", ts.lastResult.Metrics.FindingsCount)
		}

		// 9. Transition sequence: provision, execute, gate, execute(retry), gate, accept, report, cleanup
		expected := []RunnerState{
			StateProvision,
			StateExecute,
			StateGate,
			StateExecute,
			StateGate,
			StateAccept,
			StateReport,
			StateCleanup,
		}
		if len(transitions) != len(expected) {
			t.Fatalf("expected %d transitions, got %d: %v", len(expected), len(transitions), transitions)
		}
		for i, want := range expected {
			if transitions[i] != want {
				t.Fatalf("transition[%d]: expected %q, got %q", i, want, transitions[i])
			}
		}

		// 10. No escalation on success.
		if ts.escalated {
			t.Fatal("should not escalate on successful completion")
		}
	})

	t.Run("plain_engine_still_works_on_retry", func(t *testing.T) {
		// A plain RuntimeEngine should still work; the runtime uses Execute
		// on retries and injects revision context into the TaskSpec.
		eng := &stubEngine{output: gate.StageOutput{Stage: "execute", Data: "same output"}}
		gr := &stubGateRunner{results: []gate.RunResult{
			{Accepted: false, Violations: []gate.Violation{{Type: "x", Description: "bad"}}},
			{Accepted: true},
		}}
		ts := &optionRecordingTaskSource{}

		rt := newRuntime(&stubProvisioner{}, eng, gr, ts)
		err := rt.Run(context.Background())
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		if !ts.completed {
			t.Fatal("expected task to be completed")
		}
		if eng.callCount != 2 {
			t.Fatalf("expected 2 engine calls, got %d", eng.callCount)
		}
	})

	t.Run("metrics_recorded_even_on_budget_exhaustion", func(t *testing.T) {
		eng := &stubEngine{output: gate.StageOutput{Stage: "execute", Data: "output"}}
		gr := &stubGateRunner{results: []gate.RunResult{
			{Accepted: false, Results: []gate.GateResult{{GateName: "structural", Passed: false, Violations: []gate.Violation{{Type: "a"}}}}},
		}}
		ts := &optionRecordingTaskSource{}
		collector := NewInMemoryCollector()

		lease := newTestLease()
		lease.Contract.RevisionBudget = 0
		rt := NewRunnerRuntime(lease, &stubProvisioner{}, eng, gr, ts)
		rt.WithMetrics(collector)

		_ = rt.Run(context.Background())

		if ts.failed || !ts.escalated || ts.lastEscalation.Reason != EscalationReasonBudgetExhausted {
			t.Fatal("budget exhaustion must escalate without Fail")
		}

		agg, err := collector.Aggregate(context.Background())
		if err != nil {
			t.Fatalf("aggregate error: %v", err)
		}
		if agg.TotalEvaluations != 1 {
			t.Fatalf("expected 1 metric evaluation even on budget exhaustion, got %d", agg.TotalEvaluations)
		}
	})
}

// --- Escalation classifier stub ---

// stubEscalationPolicy is a test annotation carrying the per-violation
// human-decision prompt. The matching stubEscalationClassifier reads it.
type stubEscalationPolicy struct {
	question string
	options  []string
}

// stubEscalationClassifier is a test EscalationClassifier that always
// escalates and reads question/options from stubEscalationPolicy
// annotations.
type stubEscalationClassifier struct{}

func (stubEscalationClassifier) ShouldEscalate(_ []gate.Violation, _ []any) bool {
	return true
}

func (stubEscalationClassifier) EscalationPrompt(_ string, _ []gate.Violation, annotations []any, fallback string) (string, []string) {
	for _, a := range annotations {
		if p, ok := a.(stubEscalationPolicy); ok {
			return p.question, append([]string{}, p.options...)
		}
	}
	return fallback, nil
}

// --- Escalation checker stub ---

type stubEscalationChecker struct {
	targetEngine string
	ok           bool

	// captured call arguments
	calledWith struct {
		gateName      string
		attemptCount  int
		currentEngine string
	}
	callCount int
}

func (s *stubEscalationChecker) CheckEscalation(gateName string, attemptCount int, currentEngine string) (string, bool) {
	s.callCount++
	s.calledWith.gateName = gateName
	s.calledWith.attemptCount = attemptCount
	s.calledWith.currentEngine = currentEngine
	return s.targetEngine, s.ok
}

func TestRunnerRuntime_Escalation_WithChecker(t *testing.T) {
	// When an EscalationChecker is set and returns a target engine,
	// the EscalationEvent should have TargetEngine populated.
	eng := &stubEngine{output: gate.StageOutput{Stage: "execute", Data: "code"}}
	gr := &stubGateRunner{results: []gate.RunResult{
		{
			Accepted: false,
			Results: []gate.GateResult{
				{GateName: "behavioral", Passed: false, Violations: []gate.Violation{
					{Type: "correctness", Description: "bad logic"},
				}},
			},
			Violations: []gate.Violation{{Type: "correctness", Description: "bad logic"}},
		},
	}}
	ts := &optionRecordingTaskSource{}
	checker := &stubEscalationChecker{targetEngine: "codex", ok: true}

	lease := newTestLease()
	lease.Contract.RevisionBudget = 0
	lease.RequiredEngine = "claude"
	rt := NewRunnerRuntime(lease, &stubProvisioner{}, eng, gr, ts)
	rt.SetEscalationChecker(checker)

	err := rt.Run(context.Background())
	if !isHandledOutcome(err) {
		t.Fatalf("unexpected error: %v", err)
	}

	if !ts.escalated {
		t.Fatal("expected escalation event")
	}
	if ts.lastEscalation.TargetEngine != "codex" {
		t.Fatalf("expected TargetEngine %q, got %q", "codex", ts.lastEscalation.TargetEngine)
	}
	if checker.callCount != 1 {
		t.Fatalf("expected checker called once, got %d", checker.callCount)
	}
	if checker.calledWith.gateName != "behavioral" {
		t.Fatalf("expected gateName %q, got %q", "behavioral", checker.calledWith.gateName)
	}
	if checker.calledWith.currentEngine != "claude" {
		t.Fatalf("expected currentEngine %q, got %q", "claude", checker.calledWith.currentEngine)
	}
}

func TestRunnerRuntime_Escalation_WithoutChecker(t *testing.T) {
	// When no EscalationChecker is set, TargetEngine should be empty.
	eng := &stubEngine{output: gate.StageOutput{Stage: "execute", Data: "code"}}
	gr := &stubGateRunner{results: []gate.RunResult{
		{Accepted: false, Violations: []gate.Violation{{Type: "x", Description: "fail"}}},
	}}
	ts := &optionRecordingTaskSource{}

	lease := newTestLease()
	lease.Contract.RevisionBudget = 0
	rt := NewRunnerRuntime(lease, &stubProvisioner{}, eng, gr, ts)
	// No SetEscalationChecker call

	err := rt.Run(context.Background())
	if !isHandledOutcome(err) {
		t.Fatalf("unexpected error: %v", err)
	}

	if !ts.escalated {
		t.Fatal("expected escalation event")
	}
	if ts.lastEscalation.TargetEngine != "" {
		t.Fatalf("expected empty TargetEngine, got %q", ts.lastEscalation.TargetEngine)
	}
}

func TestRunnerRuntime_Escalation_CheckerNoMatch(t *testing.T) {
	// When EscalationChecker returns ok=false, TargetEngine should be empty.
	eng := &stubEngine{output: gate.StageOutput{Stage: "execute", Data: "code"}}
	gr := &stubGateRunner{results: []gate.RunResult{
		{
			Accepted: false,
			Results: []gate.GateResult{
				{GateName: "structural", Passed: false, Violations: []gate.Violation{
					{Type: "completeness", Description: "missing file"},
				}},
			},
			Violations: []gate.Violation{{Type: "completeness", Description: "missing file"}},
		},
	}}
	ts := &optionRecordingTaskSource{}
	checker := &stubEscalationChecker{targetEngine: "", ok: false}

	lease := newTestLease()
	lease.Contract.RevisionBudget = 0
	rt := NewRunnerRuntime(lease, &stubProvisioner{}, eng, gr, ts)
	rt.SetEscalationChecker(checker)

	err := rt.Run(context.Background())
	if !isHandledOutcome(err) {
		t.Fatalf("unexpected error: %v", err)
	}

	if !ts.escalated {
		t.Fatal("expected escalation event")
	}
	if ts.lastEscalation.TargetEngine != "" {
		t.Fatalf("expected empty TargetEngine, got %q", ts.lastEscalation.TargetEngine)
	}
	if checker.callCount != 1 {
		t.Fatalf("expected checker called once, got %d", checker.callCount)
	}
}

func TestRunnerRuntime_Escalation_EngineCrashSkipsChecker(t *testing.T) {
	// ENGINE_CRASH should not call the checker (no gate context).
	eng := &stubEngine{executeErr: errors.New("segfault")}
	ts := &optionRecordingTaskSource{}
	checker := &stubEscalationChecker{targetEngine: "codex", ok: true}

	lease := newTestLease()
	rt := NewRunnerRuntime(lease, &stubProvisioner{}, eng, &stubGateRunner{}, ts)
	rt.SetEscalationChecker(checker)

	err := rt.Run(context.Background())
	if !isHandledOutcome(err) {
		t.Fatalf("unexpected error: %v", err)
	}

	if !ts.failed || ts.escalated || ts.failReason != "ENGINE_CRASH: segfault" {
		t.Fatal("engine crash must Fail without Escalate")
	}
	if checker.callCount != 0 {
		t.Fatalf("expected checker not called for ENGINE_CRASH, got %d calls", checker.callCount)
	}
}

func TestRunnerRuntime_HumanReviewRequestedSkipsRevisionLoop(t *testing.T) {
	// ActionClass / RequestEscalation / Question / Options were
	// moved off gate.Violation onto the parallel
	// gate.RunResult.Annotations slice. This test wires a stub
	// EscalationClassifier that recognizes the annotation shape and
	// returns the supplied prompt/options.
	violation := gate.Violation{
		Type:        "architecture",
		Description: "choose the cache backend",
		Severity:    "high",
	}
	annotation := stubEscalationPolicy{
		question: "Which cache backend should we standardize on?",
		options:  []string{"redis", "memcached", "in-memory only"},
	}
	eng := &stubEngine{output: gate.StageOutput{Stage: "execute", Data: "code"}}
	gr := &stubGateRunner{results: []gate.RunResult{
		{
			Accepted: false,
			Results: []gate.GateResult{
				{
					GateName:    "code_review",
					Passed:      false,
					Violations:  []gate.Violation{violation},
					Annotations: []any{annotation},
				},
			},
			Violations:     []gate.Violation{violation},
			Annotations:    []any{annotation},
			GateFamilyName: "code_review",
		},
	}}
	ts := &optionRecordingTaskSource{}

	rt := newRuntime(&stubProvisioner{}, eng, gr, ts)
	rt.SetEscalationClassifier(stubEscalationClassifier{})
	err := rt.Run(WithDiagnosticSanitizer(t.Context(), func(v string) string { return v }))
	if !isHandledOutcome(err) {
		t.Fatalf("unexpected error: %v", err)
	}

	if !ts.escalated {
		t.Fatal("expected escalation event")
	}
	if ts.failed {
		t.Fatal("human review escalation should not mark the task failed")
	}
	if ts.lastEscalation.Reason != EscalationReasonHumanReviewRequest {
		t.Fatalf("expected escalation reason %q, got %q", EscalationReasonHumanReviewRequest, ts.lastEscalation.Reason)
	}
	if ts.lastEscalation.Question != "Which cache backend should we standardize on? Human review requested at code_review. architecture – choose the cache backend." {
		t.Fatalf("question = %q", ts.lastEscalation.Question)
	}
	if len(ts.lastEscalation.Options) != 3 {
		t.Fatalf("options = %v, want 3", ts.lastEscalation.Options)
	}
	if eng.callCount != 1 {
		t.Fatalf("expected 1 engine call, got %d", eng.callCount)
	}
}

// --- Transient error retry tests ---

// sequentialEngine returns a different result for each Execute call.
type sequentialEngine struct {
	results []struct {
		output gate.StageOutput
		err    error
	}
	callCount int
}

func (s *sequentialEngine) Execute(_ context.Context, _ TaskLease, _ *Workspace) (gate.StageOutput, error) {
	idx := s.callCount
	s.callCount++
	if idx >= len(s.results) {
		return gate.StageOutput{}, errors.New("sequentialEngine: no more results")
	}
	return s.results[idx].output, s.results[idx].err
}

// progressCapturingTaskSource extends stubTaskSource to capture progress messages.
type progressCapturingTaskSource struct {
	stubTaskSource
	progressMessages []string
	auditRecords     []GateEvaluationRecord
}

func (s *progressCapturingTaskSource) Progress(_ context.Context, _ string, _ int, message string) error {
	s.progressMessages = append(s.progressMessages, message)
	return s.progressErr
}

func TestIsTransientError(t *testing.T) {
	tests := []struct {
		name     string
		err      error
		output   string
		expected bool
	}{
		{"529 in error", errors.New("API returned 529: overloaded"), "", true},
		{"429 in error", errors.New("status 429"), "", true},
		{"overloaded in error", errors.New("server overloaded"), "", true},
		{"rate limit in error", errors.New("rate limit exceeded"), "", true},
		{"too many requests in error", errors.New("too many requests"), "", true},
		{"resource_exhausted in error", errors.New("resource_exhausted"), "", true},
		{"529 in output", nil, "Error: 529 overloaded", true},
		{"429 in output", nil, "HTTP 429 Too Many Requests", true},
		{"mixed case overloaded in output", nil, "Server OVERLOADED please retry", true},
		{"non-transient error", errors.New("exit code 1: compilation failed"), "", false},
		{"non-transient output", errors.New("segfault"), "core dumped", false},
		{"nil error empty output", nil, "", false},
		{"unrelated numeric", errors.New("exit code 42"), "", false},
		// Regression: a deterministic (non-transient) failure whose error
		// string embeds a path/ID containing "429"/"529" as a substring of a
		// longer digit run or alphanumeric token must NOT be retried as a
		// transient API error. This was the root cause of the flaky e2e worker
		// test: t.TempDir() suffixes like "...Fail4291135106/..." collided
		// with the bare "429" pattern, triggering ~42s of exponential-backoff
		// retries that blew past the test's terminal budget.
		{"429 inside temp-path digit run", errors.New(".../TestLocalWorkerE2E_EnqueueLeaseExecuteFail4291135106/001/bin/codex exited with error: exit status 7"), "", false},
		{"429 inside longer digit run", errors.New("worker id 14291135"), "", false},
		{"529 inside hex id output", nil, "workspace weft-ws-a529b0c1d2", false},
		// Real provider messages bound the status code with punctuation /
		// whitespace, so the whole-token rule still classifies them transient.
		{"429 as parenthesized token still transient", errors.New("provider returned (429)"), "", true},
		{"529 with trailing punctuation still transient", nil, "error: 529. overloaded backend", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := IsTransientError(tt.err, tt.output)
			if got != tt.expected {
				t.Fatalf("IsTransientError(%v, %q) = %v, want %v", tt.err, tt.output, got, tt.expected)
			}
		})
	}
}

func TestRunnerRuntime_TransientRetry_Success(t *testing.T) {
	// Engine fails twice with 529, then succeeds on the third retry.
	eng := &sequentialEngine{results: []struct {
		output gate.StageOutput
		err    error
	}{
		{gate.StageOutput{}, errors.New("API error 529: overloaded")},
		{gate.StageOutput{}, errors.New("API error 529: overloaded")},
		{gate.StageOutput{Stage: "execute", Data: "success"}, nil},
	}}
	gr := &stubGateRunner{results: []gate.RunResult{{Accepted: true}}}
	ts := &progressCapturingTaskSource{}

	rt := NewRunnerRuntime(newTestLease(), &stubProvisioner{}, eng, gr, ts)
	// Use no-op sleep for fast tests
	rt.retryWaitFunc = func(context.Context, time.Duration) error { return nil }
	rt.transientRetryMax = 3
	rt.transientBaseDelay = 1 * time.Millisecond

	err := rt.Run(context.Background())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if !ts.completed {
		t.Fatal("expected task to be completed after transient retry")
	}
	if ts.failed {
		t.Fatal("task should not have failed")
	}

	// Engine called 3 times: initial + 2 retries
	if eng.callCount != 3 {
		t.Fatalf("expected 3 engine calls, got %d", eng.callCount)
	}

	// Should have 2 retry progress messages
	if len(ts.progressMessages) != 2 {
		t.Fatalf("expected 2 progress messages, got %d: %v", len(ts.progressMessages), ts.progressMessages)
	}
	for _, msg := range ts.progressMessages {
		if !strings.Contains(msg, "Retrying after API overloaded error") {
			t.Fatalf("unexpected progress message: %s", msg)
		}
	}
}

func TestRunnerRuntime_TransientRetry_ExhaustedRetries(t *testing.T) {
	// Engine fails with 529 every time — retries exhausted, should fail with ENGINE_CRASH.
	eng := &sequentialEngine{results: []struct {
		output gate.StageOutput
		err    error
	}{
		{gate.StageOutput{}, errors.New("529 overloaded")},
		{gate.StageOutput{}, errors.New("529 overloaded")},
		{gate.StageOutput{}, errors.New("529 overloaded")},
		{gate.StageOutput{}, errors.New("529 overloaded")},
	}}
	gr := &stubGateRunner{results: []gate.RunResult{{Accepted: true}}}
	ts := &progressCapturingTaskSource{}

	rt := NewRunnerRuntime(newTestLease(), &stubProvisioner{}, eng, gr, ts)
	rt.retryWaitFunc = func(context.Context, time.Duration) error { return nil }
	rt.transientRetryMax = 3
	rt.transientBaseDelay = 1 * time.Millisecond

	err := rt.Run(context.Background())
	if !isHandledOutcome(err) {
		t.Fatalf("unexpected error: %v", err)
	}

	if !ts.failed {
		t.Fatal("expected task to fail after retries exhausted")
	}
	if !strings.Contains(ts.failReason, "ENGINE_CRASH") {
		t.Fatalf("expected ENGINE_CRASH in fail reason, got: %s", ts.failReason)
	}
	if !strings.Contains(ts.failReason, "529") {
		t.Fatalf("expected 529 in fail reason, got: %s", ts.failReason)
	}

	// 4 calls: initial + 3 retries
	if eng.callCount != 4 {
		t.Fatalf("expected 4 engine calls, got %d", eng.callCount)
	}

	// 3 retry progress messages
	if len(ts.progressMessages) != 3 {
		t.Fatalf("expected 3 progress messages, got %d", len(ts.progressMessages))
	}
}

func TestRunnerRuntime_NonTransientError_NoRetry(t *testing.T) {
	// Non-transient errors should fail immediately without retries.
	eng := &stubEngine{executeErr: errors.New("segmentation fault")}
	ts := &progressCapturingTaskSource{}

	rt := NewRunnerRuntime(newTestLease(), &stubProvisioner{}, eng, &stubGateRunner{}, ts)
	rt.retryWaitFunc = func(context.Context, time.Duration) error {
		t.Fatal("should not wait for non-transient errors")
		return nil
	}

	err := rt.Run(context.Background())
	if !isHandledOutcome(err) {
		t.Fatalf("unexpected error: %v", err)
	}

	if !ts.failed {
		t.Fatal("expected task to fail immediately")
	}
	if !strings.Contains(ts.failReason, "ENGINE_CRASH: segmentation fault") {
		t.Fatalf("unexpected fail reason: %s", ts.failReason)
	}
	// Only 1 call — no retries
	if eng.callCount != 1 {
		t.Fatalf("expected 1 engine call, got %d", eng.callCount)
	}
	if len(ts.progressMessages) != 0 {
		t.Fatalf("expected no progress messages, got %d", len(ts.progressMessages))
	}
}

func TestRunnerRuntime_TransientRetry_429RateLimit(t *testing.T) {
	// 429 errors should also be retried.
	eng := &sequentialEngine{results: []struct {
		output gate.StageOutput
		err    error
	}{
		{gate.StageOutput{}, errors.New("HTTP 429: rate limit exceeded")},
		{gate.StageOutput{Stage: "execute", Data: "done"}, nil},
	}}
	gr := &stubGateRunner{results: []gate.RunResult{{Accepted: true}}}
	ts := &progressCapturingTaskSource{}

	rt := NewRunnerRuntime(newTestLease(), &stubProvisioner{}, eng, gr, ts)
	rt.retryWaitFunc = func(context.Context, time.Duration) error { return nil }
	rt.transientRetryMax = 3
	rt.transientBaseDelay = 1 * time.Millisecond

	err := rt.Run(context.Background())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if !ts.completed {
		t.Fatal("expected task to be completed after 429 retry")
	}
	if eng.callCount != 2 {
		t.Fatalf("expected 2 engine calls, got %d", eng.callCount)
	}
}

func TestRunnerRuntime_TransientRetry_BecomesNonTransient(t *testing.T) {
	// First error is transient (529), retry hits a non-transient error — should fail immediately.
	eng := &sequentialEngine{results: []struct {
		output gate.StageOutput
		err    error
	}{
		{gate.StageOutput{}, errors.New("529 overloaded")},
		{gate.StageOutput{}, errors.New("compilation failed: syntax error")},
	}}
	ts := &progressCapturingTaskSource{}

	rt := NewRunnerRuntime(newTestLease(), &stubProvisioner{}, eng, &stubGateRunner{}, ts)
	rt.retryWaitFunc = func(context.Context, time.Duration) error { return nil }
	rt.transientRetryMax = 3
	rt.transientBaseDelay = 1 * time.Millisecond

	err := rt.Run(context.Background())
	if !isHandledOutcome(err) {
		t.Fatalf("unexpected error: %v", err)
	}

	if !ts.failed {
		t.Fatal("expected task to fail on non-transient error during retry")
	}
	if !strings.Contains(ts.failReason, "compilation failed") {
		t.Fatalf("expected non-transient error in fail reason, got: %s", ts.failReason)
	}
	// 2 calls: initial transient + 1 retry that's non-transient
	if eng.callCount != 2 {
		t.Fatalf("expected 2 engine calls, got %d", eng.callCount)
	}
}

func TestRunnerRuntime_TransientRetry_ExponentialBackoff(t *testing.T) {
	// Verify that the sleep durations follow exponential backoff.
	eng := &sequentialEngine{results: []struct {
		output gate.StageOutput
		err    error
	}{
		{gate.StageOutput{}, errors.New("529 overloaded")},
		{gate.StageOutput{}, errors.New("529 overloaded")},
		{gate.StageOutput{}, errors.New("529 overloaded")},
		{gate.StageOutput{}, errors.New("529 overloaded")},
	}}
	ts := &progressCapturingTaskSource{}

	var waitDurations []time.Duration
	rt := NewRunnerRuntime(newTestLease(), &stubProvisioner{}, eng, &stubGateRunner{}, ts)
	rt.retryWaitFunc = func(_ context.Context, d time.Duration) error {
		waitDurations = append(waitDurations, d)
		return nil
	}
	rt.transientRetryMax = 3
	rt.transientBaseDelay = 5 * time.Second

	_ = rt.Run(context.Background())

	// With jitter, each delay is in [base, base*1.5]. Verify the count and
	// that each duration falls within the expected range.
	baseDurations := []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second}
	if len(waitDurations) != len(baseDurations) {
		t.Fatalf("expected %d waits, got %d: %v", len(baseDurations), len(waitDurations), waitDurations)
	}
	for i, base := range baseDurations {
		maxDelay := base + base/2 // base * 1.5
		if waitDurations[i] < base || waitDurations[i] > maxDelay {
			t.Fatalf("wait[%d]: expected between %s and %s, got %s", i, base, maxDelay, waitDurations[i])
		}
	}
}

func TestRunnerRuntime_TransientRetry_CancelledDuringBackoffReturnsImmediately(t *testing.T) {
	rt := NewRunnerRuntime(newTestLease(), &stubProvisioner{}, &stubEngine{}, &stubGateRunner{}, &progressCapturingTaskSource{})
	rt.transientRetryMax = 1
	rt.transientBaseDelay = 500 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(25*time.Millisecond, cancel)

	start := time.Now()
	_, err := rt.retryTransient(ctx, errors.New("529 overloaded"), gate.StageOutput{}, func(context.Context) (gate.StageOutput, error) {
		t.Fatal("retry execution should not run after context cancellation")
		return gate.StageOutput{}, nil
	})
	elapsed := time.Since(start)

	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context cancellation, got %v", err)
	}
	if elapsed >= 250*time.Millisecond {
		t.Fatalf("expected cancellation during backoff, elapsed=%s", elapsed)
	}
}

type outputTailStubEngine struct {
	output string
}

func (e *outputTailStubEngine) Execute(_ context.Context, _ TaskLease, _ *Workspace) (gate.StageOutput, error) {
	return gate.StageOutput{Stage: "execute", Data: e.output}, nil
}

func (e *outputTailStubEngine) OutputTail() string {
	return e.output
}

type outputReportStubTaskSource struct {
	mu         sync.Mutex
	lastOutput string
}

func (s *outputReportStubTaskSource) AckTask(context.Context, string) error               { return nil }
func (s *outputReportStubTaskSource) Progress(context.Context, string, int, string) error { return nil }
func (s *outputReportStubTaskSource) Complete(context.Context, string, RunResult) error   { return nil }
func (s *outputReportStubTaskSource) Fail(context.Context, string, string) error          { return nil }
func (s *outputReportStubTaskSource) Escalate(context.Context, string, EscalationEvent) error {
	return nil
}
func (s *outputReportStubTaskSource) ReportOutput(_ context.Context, _ string, output string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lastOutput = output
	return nil
}

func (s *outputReportStubTaskSource) snapshotLastOutput() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastOutput
}

func TestStartOutputFlushLoop_ReportsLiveOutput(t *testing.T) {
	engine := &outputTailStubEngine{output: "streamed output"}
	taskSource := &outputReportStubTaskSource{}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	stop := StartOutputFlushLoop(ctx, "lease-1", engine, taskSource, 10*time.Millisecond)
	defer stop()

	deadline := time.Now().Add(250 * time.Millisecond)
	for time.Now().Before(deadline) {
		if taskSource.snapshotLastOutput() == "streamed output" {
			return
		}
		select {
		case <-time.After(10 * time.Millisecond):
		case <-ctx.Done():
			t.Fatalf("context cancelled while waiting for output flush: %v", ctx.Err())
		}
	}

	t.Fatal("timed out waiting for output flush")
}

func (s *progressCapturingTaskSource) RecordGateEvaluation(_ context.Context, record GateEvaluationRecord) error {
	s.auditRecords = append(s.auditRecords, record)
	return nil
}

func TestRunnerGateRunBudget(t *testing.T) {
	budget := &GateRunBudgetError{Gate: "check", Effective: time.Hour, Required: time.Hour, Remaining: time.Minute}
	ts := &progressCapturingTaskSource{}
	rt := NewRunnerRuntime(newTestLease(), &stubProvisioner{}, &stubEngine{}, &stubGateRunner{err: budget}, ts)
	err := rt.Run(t.Context())
	var handled *HandledRunError
	if !ts.failed || !errors.Is(err, budget) || !errors.As(err, &handled) || handled.Reason != GateRunBudgetReason || len(ts.auditRecords) != 1 || ts.auditRecords[0].Outcome != GateEvaluationOutcomeError {
		t.Fatalf("failed=%t err=%v audits=%+v", ts.failed, err, ts.auditRecords)
	}
}
