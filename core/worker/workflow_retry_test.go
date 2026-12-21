package worker

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

func TestWorkflowEngineEscalationPreservesOptions(t *testing.T) {
	options := []string{"Continue", "continue", "Continue", "Stop: preserve files"}
	engine := &wfMockEngine{err: &executor.EscalationError{Question: "Choose the next step", Options: options}}
	backend := &wfMockBackend{}
	provisioner := &wfMockProvisioner{rootDir: t.TempDir()}
	gates := &wfMockGateRunner{fn: func(context.Context, []string, gate.StageOutput) (*gate.RunResult, error) {
		t.Fatal("gate ran after engine escalation")
		return nil, nil
	}}
	runner := NewWorkflowRunner(backend, func(string) (executor.RuntimeEngine, error) { return engine, nil }, provisioner, gates)
	lease := newTestLease("software-engineering", "needs_design", "completed")
	err := runner.RunWorkflow(t.Context(), &lease)
	var handled *executor.HandledRunError
	if !errors.As(err, &handled) || len(backend.escalateCalls) != 1 || len(backend.failCalls) != 0 || len(backend.completeCalls) != 0 || engine.executeCalls != 1 {
		t.Fatalf("expected one workflow engine escalation: reports=%d attempts=%d err=%v", len(backend.escalateCalls), engine.executeCalls, err)
	}
	event := backend.escalateCalls[0].event
	if event.Question != "Choose the next step" {
		t.Fatalf("workflow escalation question lost: %q", event.Question)
	}
	if !slices.Equal(event.Options, options) {
		t.Fatalf("workflow escalation options lost or changed: got %q, want %q", event.Options, options)
	}
}

// TestInjectResumeDecisions verifies the helper function directly.
func TestInjectResumeDecisions(t *testing.T) {
	// When TaskSpec is valid JSON (the structured path), decisions must be
	// injected as a structured map key and the spec re-marshaled so it stays
	// valid JSON — otherwise the json.Unmarshal check in injectRevisionIntoLease
	// fails and a later revision is forced back to text-only mode.
	t.Run("json_spec_stays_valid_json", func(t *testing.T) {
		lease := &executor.TaskLease{LeaseGeneration: "1", LeaseTimeout: time.Minute,
			TaskID:   "task-1",
			TaskSpec: json.RawMessage(`{"title":"original"}`),
			ResumeDecisions: []executor.ResumeDecision{
				{ID: "d1", Question: "What color?", Answer: "Blue", DecisionType: "escalation_answer"},
				{ID: "d2", Question: "What size?", Answer: "Large", DecisionType: "escalation_answer"},
			},
		}

		result := injectResumeDecisions(lease)

		if result == lease {
			t.Error("expected a new lease, not the original")
		}

		// Regression: the augmented spec must still be valid JSON.
		var spec map[string]any
		if err := json.Unmarshal(result.TaskSpec, &spec); err != nil {
			t.Fatalf("expected augmented TaskSpec to remain valid JSON, got error: %v\nspec: %s", err, result.TaskSpec)
		}

		// Original JSON fields must be preserved.
		if title, _ := spec["title"].(string); title != "original" {
			t.Errorf("original field title = %q, want %q", title, "original")
		}

		// Decisions must be injected as a structured key, not prepended text.
		rawDecisions, ok := spec["resume_decisions"].([]any)
		if !ok {
			t.Fatalf("expected resume_decisions to be a structured array, got %T", spec["resume_decisions"])
		}
		if len(rawDecisions) != 2 {
			t.Fatalf("expected 2 resume_decisions, got %d", len(rawDecisions))
		}
		d0, _ := rawDecisions[0].(map[string]any)
		if q, _ := d0["question"].(string); q != "What color?" {
			t.Errorf("decision 0 question = %q, want %q", q, "What color?")
		}
		if a, _ := d0["answer"].(string); a != "Blue" {
			t.Errorf("decision 0 answer = %q, want %q", a, "Blue")
		}
		d1, _ := rawDecisions[1].(map[string]any)
		if q, _ := d1["question"].(string); q != "What size?" {
			t.Errorf("decision 1 question = %q, want %q", q, "What size?")
		}
		if a, _ := d1["answer"].(string); a != "Large" {
			t.Errorf("decision 1 answer = %q, want %q", a, "Large")
		}

		// The markdown preamble must NOT be present on the JSON path.
		if strings.Contains(string(result.TaskSpec), "## Resolved Escalation Context") {
			t.Error("JSON spec should not get the markdown preamble")
		}
	})

	// When TaskSpec is NOT valid JSON, fall back to the markdown-prepend path.
	t.Run("non_json_spec_falls_back_to_markdown", func(t *testing.T) {
		lease := &executor.TaskLease{LeaseGeneration: "1", LeaseTimeout: time.Minute,
			TaskID:   "task-non-json",
			TaskSpec: json.RawMessage("Implement the login form.\nUse the design in figma."),
			ResumeDecisions: []executor.ResumeDecision{
				{ID: "d1", Question: "What color?", Answer: "Blue", DecisionType: "escalation_answer"},
			},
		}

		result := injectResumeDecisions(lease)

		if result == lease {
			t.Error("expected a new lease, not the original")
		}

		specStr := string(result.TaskSpec)
		if !strings.Contains(specStr, "Resolved Escalation Context") {
			t.Error("missing markdown header on non-JSON fallback")
		}
		if !strings.Contains(specStr, "What color?") {
			t.Error("missing question on non-JSON fallback")
		}
		if !strings.Contains(specStr, "Blue") {
			t.Error("missing answer on non-JSON fallback")
		}
		if !strings.Contains(specStr, "Implement the login form.") {
			t.Error("original (non-JSON) task spec not preserved")
		}
	})

	t.Run("empty_decisions", func(t *testing.T) {
		lease := &executor.TaskLease{LeaseGeneration: "1", LeaseTimeout: time.Minute,
			TaskID:   "task-2",
			TaskSpec: json.RawMessage(`{"title":"original"}`),
		}

		result := injectResumeDecisions(lease)

		if result != lease {
			t.Error("expected same lease when no decisions")
		}
	})
}

// TestInjectResumeDecisions_StructuredRevisionStillWorks is the behavioral
// guard: after a JSON spec is augmented with resume decisions, a subsequent
// injectRevisionIntoLease call must still take the structured JSON path (not
// fall back to a text preamble), and the engine must see BOTH the resume
// decisions AND the original JSON fields.
func TestInjectResumeDecisions_StructuredRevisionStillWorks(t *testing.T) {
	lease := &executor.TaskLease{LeaseGeneration: "1", LeaseTimeout: time.Minute,
		TaskID:   "task-chain",
		TaskSpec: json.RawMessage(`{"title":"implement feature","goal":"ship it"}`),
		ResumeDecisions: []executor.ResumeDecision{
			{ID: "d1", Question: "Which DB?", Answer: "Postgres", DecisionType: "escalation_answer"},
		},
	}

	augmented := injectResumeDecisions(lease)

	// Now run a revision injection on the augmented spec, as the workflow would
	// on a later gate rejection.
	findings := []gate.Violation{
		{Type: "security", Description: "add input validation", Severity: "HIGH"},
	}
	injectRevisionIntoLease(augmented, 1, "code_review", findings, []any{"AUTO_FIX"}, NewFakeActionClassProvider(), "", nil)

	// The spec must STILL be valid JSON (structured path preserved end-to-end).
	var spec map[string]any
	if err := json.Unmarshal(augmented.TaskSpec, &spec); err != nil {
		t.Fatalf("expected spec to remain valid JSON after resume+revision, got error: %v\nspec: %s", err, augmented.TaskSpec)
	}

	// Original JSON fields survive.
	if title, _ := spec["title"].(string); title != "implement feature" {
		t.Errorf("original title = %q, want %q", title, "implement feature")
	}
	if goal, _ := spec["goal"].(string); goal != "ship it" {
		t.Errorf("original goal = %q, want %q", goal, "ship it")
	}

	// Resume decisions are present and structured.
	rawDecisions, ok := spec["resume_decisions"].([]any)
	if !ok || len(rawDecisions) != 1 {
		t.Fatalf("expected 1 structured resume_decision, got %v (%T)", spec["resume_decisions"], spec["resume_decisions"])
	}
	d0, _ := rawDecisions[0].(map[string]any)
	if a, _ := d0["answer"].(string); a != "Postgres" {
		t.Errorf("resume decision answer = %q, want %q", a, "Postgres")
	}

	// Revision was injected via the STRUCTURED path (proves resume injection
	// did not break the json.Unmarshal check in injectRevisionIntoLease).
	revision, ok := spec["revision"].(map[string]any)
	if !ok {
		t.Fatalf("expected structured revision key (text fallback indicates JSON was broken); got %T", spec["revision"])
	}
	revFindings, _ := revision["findings"].([]any)
	if len(revFindings) != 1 {
		t.Fatalf("expected 1 structured revision finding, got %d", len(revFindings))
	}
}

// --- retry prompt augmentation tests ---
//
// ActionClass moved off gate.Violation onto the parallel
// gate.RunResult.Annotations slice via the plugin's RetryPolicyProvider.
// Tests below feed string ActionClass labels through the annotations
// slice and use NewFakeActionClassProvider as the policy seam.

func TestBuildRetryPrompt_AutoFixOnly(t *testing.T) {
	violations := []gate.Violation{
		{Type: "security", Description: "SQL injection in query builder", Severity: "CRITICAL"},
		{Type: "testing", Description: "Missing unit test for edge case", Severity: "HIGH"},
	}
	annotations := []any{"AUTO_FIX", "AUTO_FIX"}

	prompt := BuildRetryPrompt("Revise the implementation using the findings below.", violations, annotations, NewFakeActionClassProvider())

	if !strings.Contains(prompt, "Revise the implementation using the findings below.") {
		t.Error("missing template")
	}
	if !strings.Contains(prompt, "## Retry Findings") {
		t.Error("missing header")
	}
	if !strings.Contains(prompt, "### AUTO_FIX") {
		t.Error("missing AUTO_FIX section")
	}
	if !strings.Contains(prompt, "Use the retry guidance declared for the active process state") {
		t.Error("missing generic action-class guidance")
	}
	if !strings.Contains(prompt, "SQL injection in query builder") {
		t.Error("missing first finding description")
	}
	if !strings.Contains(prompt, "Missing unit test for edge case") {
		t.Error("missing second finding description")
	}
	if !strings.Contains(prompt, "[CRITICAL]") {
		t.Error("missing severity for first finding")
	}
	if strings.Contains(prompt, "### HUMAN_DECISION") {
		t.Error("should not contain HUMAN_DECISION section when there are none")
	}
}

func TestBuildRetryPrompt_HumanDecisionOnly(t *testing.T) {
	violations := []gate.Violation{
		{Type: "architecture", Description: "Circular dependency between modules", Severity: "HIGH"},
	}
	annotations := []any{"HUMAN_DECISION"}

	prompt := BuildRetryPrompt("", violations, annotations, NewFakeActionClassProvider())

	if !strings.Contains(prompt, "### HUMAN_DECISION") {
		t.Error("missing HUMAN_DECISION section")
	}
	if !strings.Contains(prompt, "Use the retry guidance declared for the active process state") {
		t.Error("missing generic action-class guidance")
	}
	if !strings.Contains(prompt, "Circular dependency between modules") {
		t.Error("missing finding description")
	}
	if strings.Contains(prompt, "### AUTO_FIX") {
		t.Error("should not contain AUTO_FIX section when there are none")
	}
}

func TestBuildRetryPrompt_Mixed(t *testing.T) {
	violations := []gate.Violation{
		{Type: "security", Description: "Use parameterized queries", Severity: "CRITICAL"},
		{Type: "architecture", Description: "Module coupling too high", Severity: "HIGH"},
		{Type: "performance", Description: "N+1 query pattern detected", Severity: "MEDIUM"},
	}
	annotations := []any{"AUTO_FIX", "HUMAN_DECISION", "ESCALATE"}

	prompt := BuildRetryPrompt("", violations, annotations, NewFakeActionClassProvider())

	if !strings.Contains(prompt, "### AUTO_FIX") {
		t.Error("missing AUTO_FIX section")
	}
	if !strings.Contains(prompt, "### HUMAN_DECISION") {
		t.Error("missing HUMAN_DECISION section")
	}
	if !strings.Contains(prompt, "### ESCALATE") {
		t.Error("missing ESCALATE section")
	}
	if !strings.Contains(prompt, "Use the retry guidance declared for the active process state") {
		t.Error("missing generic action-class guidance")
	}
}

func TestBuildRetryPrompt_Empty(t *testing.T) {
	prompt := BuildRetryPrompt("", nil, nil, NewFakeActionClassProvider())
	if prompt != "" {
		t.Errorf("expected empty string for nil violations, got %q", prompt)
	}

	prompt = BuildRetryPrompt("", []gate.Violation{}, nil, NewFakeActionClassProvider())
	if prompt != "" {
		t.Errorf("expected empty string for empty violations, got %q", prompt)
	}
}

func TestBuildRetryPrompt_DefaultSeverity(t *testing.T) {
	violations := []gate.Violation{
		{Type: "style", Description: "Inconsistent naming"},
	}
	annotations := []any{"AUTO_FIX"}

	prompt := BuildRetryPrompt("", violations, annotations, NewFakeActionClassProvider())

	if !strings.Contains(prompt, "[INFO]") {
		t.Error("expected default severity INFO when Severity is empty")
	}
}

func TestBuildRetryPrompt_KBResolved(t *testing.T) {
	// When KB auto-resolves a HUMAN_DECISION finding, the gate service changes
	// the policy ActionClass to AUTO_FIX and appends KB context to the
	// Description. The prompt should render this enriched description.
	violations := []gate.Violation{
		{
			Type:        "architecture",
			Description: "Use JWT not sessions [KB Decision: approved 2026-01-15 — Use JWT for auth]",
			Severity:    "HIGH",
		},
	}
	annotations := []any{"AUTO_FIX"}

	prompt := BuildRetryPrompt("", violations, annotations, NewFakeActionClassProvider())

	if !strings.Contains(prompt, "KB Decision") {
		t.Error("expected KB context to appear in the prompt")
	}
	if !strings.Contains(prompt, "Use JWT not sessions") {
		t.Error("expected original description to be preserved")
	}
}

func TestAugmentLeaseForRetry(t *testing.T) {
	lease := &executor.TaskLease{LeaseGeneration: "1", LeaseTimeout: time.Minute,
		TaskID:   "task-review-1",
		TaskSpec: json.RawMessage(`{"title":"implement feature"}`),
	}
	violations := []gate.Violation{
		{Type: "security", Description: "SQL injection", Severity: "CRITICAL"},
	}
	annotations := []any{"AUTO_FIX"}

	result := AugmentLeaseForRetry(lease, "Revise the implementation using the findings below.", violations, annotations, NewFakeActionClassProvider())

	if result == lease {
		t.Error("expected a new lease, not the original")
	}

	specStr := string(result.TaskSpec)
	if !strings.Contains(specStr, "## Retry Findings") {
		t.Error("retry prompt not prepended to TaskSpec")
	}
	if !strings.Contains(specStr, "SQL injection") {
		t.Error("finding description not in augmented spec")
	}
	if !strings.Contains(specStr, `{"title":"implement feature"}`) {
		t.Error("original task spec not preserved")
	}
}

func TestAugmentLeaseForRetry_NoFindings(t *testing.T) {
	lease := &executor.TaskLease{LeaseGeneration: "1", LeaseTimeout: time.Minute,
		TaskID:   "task-review-2",
		TaskSpec: json.RawMessage(`{"title":"original"}`),
	}

	result := AugmentLeaseForRetry(lease, "", nil, nil, NewFakeActionClassProvider())
	if result != lease {
		t.Error("expected same lease when no violations")
	}

	result = AugmentLeaseForRetry(lease, "", []gate.Violation{}, nil, NewFakeActionClassProvider())
	if result != lease {
		t.Error("expected same lease when empty violations")
	}
}

// --- partitionViolations tests ---

func TestPartitionViolations_AllAutoFix(t *testing.T) {
	violations := []gate.Violation{
		{Type: "style", Description: "long line"},
		{Type: "naming", Description: "bad name"},
		{Type: "docs", Description: "missing doc"},
	}
	annotations := []any{"AUTO_FIX", "", nil}
	autoFix, _, escalate, _ := NewFakeActionClassProvider().Partition("g", violations, annotations)
	if len(autoFix) != 3 {
		t.Errorf("expected 3 autoFix, got %d", len(autoFix))
	}
	if len(escalate) != 0 {
		t.Errorf("expected 0 escalate, got %d", len(escalate))
	}
}

func TestPartitionViolations_AllEscalate(t *testing.T) {
	violations := []gate.Violation{
		{Type: "architecture", Description: "choose backend"},
		{Type: "scope", Description: "unclear requirement"},
	}
	annotations := []any{"HUMAN_DECISION", "ESCALATE"}
	autoFix, _, escalate, _ := NewFakeActionClassProvider().Partition("g", violations, annotations)
	if len(autoFix) != 0 {
		t.Errorf("expected 0 autoFix, got %d", len(autoFix))
	}
	if len(escalate) != 2 {
		t.Errorf("expected 2 escalate, got %d", len(escalate))
	}
}

func TestPartitionViolations_Mixed(t *testing.T) {
	violations := []gate.Violation{
		{Type: "style", Description: "long line"},
		{Type: "architecture", Description: "choose backend"},
		{Type: "naming", Description: "bad name"},
		{Type: "scope", Description: "unclear requirement"},
	}
	annotations := []any{"AUTO_FIX", "HUMAN_DECISION", nil, "ESCALATE"}
	autoFix, _, escalate, _ := NewFakeActionClassProvider().Partition("g", violations, annotations)
	if len(autoFix) != 2 {
		t.Errorf("expected 2 autoFix, got %d", len(autoFix))
	}
	if len(escalate) != 2 {
		t.Errorf("expected 2 escalate, got %d", len(escalate))
	}
}

func TestPartitionViolations_Empty(t *testing.T) {
	autoFix, _, escalate, _ := NewFakeActionClassProvider().Partition("g", nil, nil)
	if len(autoFix) != 0 {
		t.Errorf("expected 0 autoFix, got %d", len(autoFix))
	}
	if len(escalate) != 0 {
		t.Errorf("expected 0 escalate, got %d", len(escalate))
	}
}

// TestWorkflowRunner_EscalateOnlyViolations verifies that when all gate
// violations are HUMAN_DECISION or ESCALATE, the workflow escalates immediately
// without entering the revision loop.
func TestWorkflowRunner_EscalateOnlyViolations(t *testing.T) {
	eng := &wfMockEngine{output: gate.StageOutput{Stage: "design", Data: "design artifact"}}
	gr := &wfMockGateRunner{fn: func(_ context.Context, gateNames []string, _ gate.StageOutput) (*gate.RunResult, error) {
		if len(gateNames) > 0 && gateNames[0] == "design_review" {
			return &gate.RunResult{
				Accepted:       false,
				GateFamilyName: "design_review",
				Violations: []gate.Violation{
					{Type: "architecture", Description: "choose cache backend", Severity: "high"},
					{Type: "scope", Description: "unclear data model", Severity: "high"},
				},
				Annotations: []any{"HUMAN_DECISION", "ESCALATE"},
				Results: []gate.GateResult{
					{Passed: false, GateName: "design_review"},
				},
			}, nil
		}
		if len(gateNames) > 0 {
			return approveResult(gateNames[0]), nil
		}
		return approveResult("unknown"), nil
	}}
	backend := &wfMockBackend{}
	prov := &wfMockProvisioner{}

	factory := func(_ string) (executor.RuntimeEngine, error) {
		return eng, nil
	}

	runner := NewWorkflowRunner(backend, factory, prov, gr)
	runner.SetRetryPolicyProvider(NewFakeActionClassProvider())
	lease := newTestLease("software-engineering", "needs_design", "completed")

	err := runner.RunWorkflow(context.Background(), &lease)
	if !isHandledOutcome(err) {
		t.Fatalf("RunWorkflow returned error: %v", err)
	}

	backend.mu.Lock()
	defer backend.mu.Unlock()

	// Should have escalated.
	if len(backend.escalateCalls) == 0 {
		t.Fatal("expected escalation for HUMAN_DECISION violations")
	}
	evt := backend.escalateCalls[0].event
	if evt.Reason != executor.EscalationReasonHumanReviewRequest {
		t.Errorf("escalation reason = %q, want %q", evt.Reason, executor.EscalationReasonHumanReviewRequest)
	}
	if evt.Metadata["workflow_state"] != "escalated" {
		t.Errorf("workflow_state = %q, want %q", evt.Metadata["workflow_state"], "escalated")
	}
	if evt.Question == "" {
		t.Fatal("expected escalation question to be populated")
	}
	if len(evt.Options) == 0 {
		t.Fatal("expected escalation options to be populated")
	}

	// Engine should have been called exactly once (no revision loop).
	eng.mu.Lock()
	totalExec := eng.executeCalls
	eng.mu.Unlock()
	if totalExec != 1 {
		t.Errorf("expected 1 engine execution (no revision), got %d", totalExec)
	}
}

// TestWorkflowRunner_MixedViolations verifies that mixed AUTO_FIX and
// HUMAN_DECISION violations trigger escalation for the human-decision
// findings and end the lease before any automatic revision.
func TestWorkflowRunner_MixedViolations(t *testing.T) {
	designAttempt := 0
	eng := &wfMockEngine{output: gate.StageOutput{Stage: "design", Data: "design artifact"}}
	gr := &wfMockGateRunner{fn: func(_ context.Context, gateNames []string, _ gate.StageOutput) (*gate.RunResult, error) {
		if len(gateNames) > 0 && gateNames[0] == "design_review" {
			designAttempt++
			if designAttempt == 1 {
				// First attempt: mixed violations.
				return &gate.RunResult{
					Accepted:       false,
					GateFamilyName: "design_review",
					Violations: []gate.Violation{
						{Type: "style", Description: "formatting issue", Severity: "low"},
						{Type: "architecture", Description: "choose cache backend", Severity: "high"},
					},
					Annotations: []any{"AUTO_FIX", "HUMAN_DECISION"},
					Results: []gate.GateResult{
						{Passed: false, GateName: "design_review"},
					},
				}, nil
			}
			// Second attempt: approve.
			return approveResult("design_review"), nil
		}
		if len(gateNames) > 0 {
			return approveResult(gateNames[0]), nil
		}
		return approveResult("unknown"), nil
	}}
	backend := &wfMockBackend{}
	prov := &wfMockProvisioner{}

	factory := func(_ string) (executor.RuntimeEngine, error) {
		return eng, nil
	}

	runner := NewWorkflowRunner(backend, factory, prov, gr)
	runner.SetRetryPolicyProvider(NewFakeActionClassProvider())
	lease := newTestLease("software-engineering", "needs_design", "completed")

	err := runner.RunWorkflow(context.Background(), &lease)
	if !isHandledOutcome(err) {
		t.Fatalf("RunWorkflow returned error: %v", err)
	}

	backend.mu.Lock()
	defer backend.mu.Unlock()

	// Should have escalated for the HUMAN_DECISION violation.
	hasHumanDecisionEscalation := false
	for _, esc := range backend.escalateCalls {
		if esc.event.Reason == executor.EscalationReasonHumanReviewRequest {
			hasHumanDecisionEscalation = true
		}
	}
	if !hasHumanDecisionEscalation {
		t.Error("expected HUMAN_REVIEW_REQUESTED escalation for mixed violations")
	}
	for _, esc := range backend.escalateCalls {
		if esc.event.Reason == executor.EscalationReasonHumanReviewRequest && esc.event.Metadata["workflow_state"] != "escalated" {
			t.Errorf("workflow_state = %q, want %q", esc.event.Metadata["workflow_state"], "escalated")
		}
	}

	// Mixed rejection is terminal, including its automatic findings.
	eng.mu.Lock()
	execCalls := eng.executeCalls
	taskSpecs := append([]json.RawMessage(nil), eng.taskSpecs...)
	eng.mu.Unlock()

	if execCalls != 1 {
		t.Errorf("ordinary work after escalation: executions=%d want=1", execCalls)
	}

	// Neither class of finding enters a later execution.
	if taskSpecsContainRevision(taskSpecs, "formatting issue") {
		t.Fatal("revision injected after terminal escalation")
	}
	if taskSpecsContainRevision(taskSpecs, "choose cache backend") {
		t.Error("revision context should not include HUMAN_DECISION finding")
	}

	// Escalation is the sole terminal report and preserves the workspace.
	if len(backend.completeCalls) != 0 || len(backend.failCalls) != 0 || len(backend.escalateCalls) != 1 || prov.cleanedUp != 0 || designAttempt != 1 {
		t.Error("terminal escalation continued work, reported again or removed workspace")
	}
}

// TestWorkflowRunner_AutoFixOnlyViolations verifies that violations with
// AUTO_FIX (or empty) ActionClass continue the revision loop without escalation.
func TestWorkflowRunner_AutoFixOnlyViolations(t *testing.T) {
	designAttempt := 0
	eng := &wfMockEngine{output: gate.StageOutput{Stage: "design", Data: "design artifact"}}
	gr := &wfMockGateRunner{fn: func(_ context.Context, gateNames []string, _ gate.StageOutput) (*gate.RunResult, error) {
		if len(gateNames) > 0 && gateNames[0] == "design_review" {
			designAttempt++
			if designAttempt == 1 {
				return &gate.RunResult{
					Accepted:       false,
					GateFamilyName: "design_review",
					Violations: []gate.Violation{
						{Type: "style", Description: "formatting", Severity: "low"},
						{Type: "naming", Description: "bad name", Severity: "medium"},
					},
					Annotations: []any{"AUTO_FIX", nil},
					Results: []gate.GateResult{
						{Passed: false, GateName: "design_review"},
					},
				}, nil
			}
			return approveResult("design_review"), nil
		}
		if len(gateNames) > 0 {
			return approveResult(gateNames[0]), nil
		}
		return approveResult("unknown"), nil
	}}
	backend := &wfMockBackend{}
	prov := &wfMockProvisioner{}

	factory := func(_ string) (executor.RuntimeEngine, error) {
		return eng, nil
	}

	runner := NewWorkflowRunner(backend, factory, prov, gr)
	runner.SetRetryPolicyProvider(NewFakeActionClassProvider())
	lease := newTestLease("software-engineering", "needs_design", "completed")

	err := runner.RunWorkflow(context.Background(), &lease)
	if err != nil {
		t.Fatalf("RunWorkflow returned error: %v", err)
	}

	backend.mu.Lock()
	defer backend.mu.Unlock()

	// No HUMAN_DECISION escalation should have occurred.
	for _, esc := range backend.escalateCalls {
		if esc.event.Reason == executor.EscalationReasonHumanReviewRequest {
			t.Error("expected no HUMAN_REVIEW_REQUESTED escalation for AUTO_FIX-only violations")
		}
	}

	// Workflow should have completed.
	if len(backend.completeCalls) == 0 {
		t.Error("expected workflow to complete")
	}

	// Engine should have done a revision.
	eng.mu.Lock()
	execCalls := eng.executeCalls
	taskSpecs := append([]json.RawMessage(nil), eng.taskSpecs...)
	eng.mu.Unlock()
	if execCalls < 2 {
		t.Errorf("expected at least 2 execute calls for AUTO_FIX violations, got %d", execCalls)
	}
	if !taskSpecsContainRevision(taskSpecs, "formatting") && !taskSpecsContainRevision(taskSpecs, "bad name") {
		t.Fatal("expected revision context (JSON or text preamble) in task spec for AUTO_FIX violations")
	}
}

func taskSpecsContainRevision(taskSpecs []json.RawMessage, needle string) bool {
	for _, taskSpec := range taskSpecs {
		var spec map[string]any
		if err := json.Unmarshal(taskSpec, &spec); err == nil {
			revision, ok := spec["revision"].(map[string]any)
			if !ok {
				continue
			}
			findings, ok := revision["findings"].([]any)
			if !ok {
				continue
			}
			for _, raw := range findings {
				finding, ok := raw.(map[string]any)
				if !ok {
					continue
				}
				message, _ := finding["message"].(string)
				if strings.Contains(message, needle) {
					return true
				}
			}
			continue
		}
		specStr := string(taskSpec)
		if strings.Contains(specStr, "REVISION") && strings.Contains(specStr, needle) {
			return true
		}
	}
	return false
}

func TestGateEscalationStoresFinding(t *testing.T) {
	f := newWorkflowContractFixture(t)
	f.lease.Workflow.ProcessYAML = strings.NewReplacer("gate: inspect", "gate: earlier\n - transition: {from: working, to: checked}\n   gate: verification", "executor_action: execute}", "executor_action: execute, escalation_state: paused}\n - {name: paused, escalation_handler: pause}").Replace(terminalProcess) + "hints:\n  escalation_handler.pause: Surface the exact question\n"
	f.gates.fn = func(_ context.Context, names []string, _ int) (*gate.RunResult, error) {
		if names[0] == "earlier" {
			r := approveResult(names[0])
			r.Violations = []gate.Violation{{Description: "earlier warning"}}
			return r, nil
		}
		r := workflowContractReject(names[0])
		r.Violations = []gate.Violation{{Description: "Test checkout failed"}, {Description: "automatic correction"}}
		r.Annotations = []any{"HUMAN_DECISION", "AUTO_FIX"}
		return r, nil
	}
	assertHandled(t, f.runner(false, nil).RunWorkflow(executor.WithDiagnosticSanitizer(t.Context(), func(s string) string { return s }), f.lease))
	f.trace.wantReports(t, "escalate")
	e := f.backend.events[0]
	if f.gates.calls != 2 || e.Reason != executor.EscalationReasonHumanReviewRequest || e.Question != "Human review requested at verification. Test checkout failed. What should change?" || e.Metadata["workflow_state"] != "paused" || !slices.Equal(e.Options, []string{"Address the reported issue"}) {
		t.Fatalf("question=%q metadata=%v options=%q", e.Question, e.Metadata, e.Options)
	}
}
