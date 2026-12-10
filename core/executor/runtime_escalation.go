package executor

import (
	"encoding/json"
	"fmt"
	"strings"

	"wefthq.dev/weft/core/gate"
)

const (
	EscalationReasonBudgetExhausted    = "BUDGET_EXHAUSTED"
	EscalationReasonHumanReviewRequest = "HUMAN_REVIEW_REQUESTED"
	EscalationReasonEngineCrash        = "ENGINE_CRASH"
	EscalationReasonGateError          = "GATE_ERROR"
	EscalationReasonWorkspaceFailure   = "WORKSPACE_FAILURE"
	EscalationReasonAckFailed          = "ACK_FAILED"
	EscalationReasonGateUnavailable    = "GATE_UNAVAILABLE"
	// EscalationReasonGateInvocationBlocked: a held refusal stops the run.
	EscalationReasonGateInvocationBlocked = "GATE_INVOCATION_BLOCKED"
	// EscalationReasonNoEvaluatedGatePass identifies a refused workflow completion.
	EscalationReasonNoEvaluatedGatePass = "NO_EVALUATED_GATE_PASS"
	// EscalationReasonGateInvocationStateUnrecoverable: a resumed checkpoint
	// records no invocation state for its run, so a verifying store cannot be
	// given an identity for the remaining gates.
	EscalationReasonGateInvocationStateUnrecoverable = "GATE_INVOCATION_STATE_UNRECOVERABLE"
)

// EscalationChecker resolves escalation targets without requiring the
// runtime to know about process definitions. Callers wire this to
// Orchestrator.CheckEscalation via an adapter that satisfies this interface.
type EscalationChecker interface {
	// CheckEscalation evaluates escalation policies for a gate failure.
	// Returns the target engine name and true if escalation should happen,
	// or ("", false) if no policy matched.
	CheckEscalation(gateName string, attemptCount int, currentEngine string) (targetEngine string, ok bool)
}

// EscalationEvent carries full diagnostic context when a task cannot be
// completed by its current executor. The TaskSource receiver uses this to
// decide whether to reassign the task or surface the escalation.
type EscalationEvent struct {
	// Diagnostic is the typed projection of the finalizer's selected explanation.
	Diagnostic *FailureDiagnostic `json:"diagnostic,omitempty"`

	// TaskID identifies the task that could not be completed.
	TaskID string `json:"task_id"`

	// Reason is a machine-readable code such as BUDGET_EXHAUSTED,
	// HUMAN_REVIEW_REQUESTED, ENGINE_CRASH, GATE_ERROR, WORKSPACE_FAILURE,
	// ACK_FAILED, or GATE_UNAVAILABLE.
	Reason string `json:"reason"`

	// GateHistory contains flattened gate results from every attempt,
	// ordered chronologically.
	GateHistory []GateAttempt `json:"gate_history"`

	// RevisionCount is the number of revision cycles that were attempted.
	RevisionCount int `json:"revision_count"`

	// RevisionBudget is the maximum number of revisions that were allowed.
	RevisionBudget int `json:"revision_budget"`

	// TaskSpec is the original task specification, preserved verbatim.
	TaskSpec json.RawMessage `json:"task_spec"`

	// Question is the human-facing prompt that should be answered before the
	// task can resume.
	Question string `json:"question,omitempty"`

	// Options suggests concrete responses the human can choose from.
	Options []string `json:"options,omitempty"`

	// Metadata carries extra execution context needed to resume work.
	Metadata map[string]string `json:"metadata,omitempty"`

	// TargetEngine is the suggested engine for re-dispatch, resolved from
	// escalation policies. Empty if no policy matched or no alternative
	// engine is available.
	TargetEngine string `json:"target_engine,omitempty"`

	// Dehydration carries the full workspace and execution context when a
	// remote worker suspends while waiting for an external decision. Nil for
	// local workers (which preserve the worktree on disk) and for
	// non-suspension escalations. Remote backends read this to persist enough
	// context for a later resume.
	Dehydration *DehydrationPayload `json:"dehydration,omitempty"`
}

// EscalationClassifier is the seam between the neutral runtime and
// the active plugin's human-decision workflow policy. It mirrors a subset of
// `core/worker.RetryPolicyProvider` so the runtime can ask the active
// plugin whether to escalate without importing core/worker (which would
// create a dependency cycle).
//
// Plugins implement this interface (or have their RetryPolicyProvider
// satisfy it) and register an instance via
// RunnerRuntime.SetEscalationClassifier.
//
// When no classifier is registered the runtime treats every violation
// as auto-fix and never requests human review — preserving the "core
// owns no domain" rule.
type EscalationClassifier interface {
	// ShouldEscalate returns true if any violation requires human
	// review. The annotations slice is the opaque per-violation
	// policy from gate.RunResult.Annotations.
	ShouldEscalate(violations []gate.Violation, annotations []any) bool

	// EscalationPrompt returns the human-facing question and options
	// for the given violations. Returns ("", nil) to let the caller
	// fall back to its built-in default.
	EscalationPrompt(gateName string, violations []gate.Violation, annotations []any, fallback string) (question string, options []string)
}

// noopEscalationClassifier is the trivially permissive classifier used
// when no plugin registers one. Never escalates; never supplies a
// custom prompt.
type noopEscalationClassifier struct{}

func (noopEscalationClassifier) ShouldEscalate(_ []gate.Violation, _ []any) bool {
	return false
}

func (noopEscalationClassifier) EscalationPrompt(_ string, _ []gate.Violation, _ []any, _ string) (string, []string) {
	return "", nil
}

// escalationRequested asks the active classifier whether the violations
// warrant routing to a human. Falls back to the noop classifier (which
// always returns false) when none is configured.
func escalationRequested(classifier EscalationClassifier, violations []gate.Violation, annotations []any) bool {
	if classifier == nil {
		classifier = noopEscalationClassifier{}
	}
	return classifier.ShouldEscalate(violations, annotations)
}

// buildHumanReviewPrompt asks the classifier for the human-facing
// prompt. When the classifier returns empty values, falls back to a
// summary built from the violation descriptions.
func buildHumanReviewPrompt(classifier EscalationClassifier, gateName string, violations []gate.Violation, annotations []any) (string, []string) {
	if classifier == nil {
		classifier = noopEscalationClassifier{}
	}
	fallback := defaultHumanReviewQuestion(gateName, violations)
	question, options := classifier.EscalationPrompt(gateName, violations, annotations, fallback)
	if question == "" {
		question = fallback
	}
	if len(options) == 0 {
		options = []string{
			"Provide the preferred approach and resume",
			"Request another revision with specific guidance",
			"Cancel or re-scope the task",
		}
	}
	return question, options
}

// defaultHumanReviewQuestion builds the canned summary used when the
// classifier does not supply a custom prompt. Identical wording to the
// original fallback so downstream tooling sees the same string.
func defaultHumanReviewQuestion(gateName string, violations []gate.Violation) string {
	var summaries []string
	for _, v := range violations {
		summary := strings.TrimSpace(v.Description)
		if summary != "" {
			summaries = append(summaries, summary)
		}
	}
	question := "Human review requested after gate rejection"
	if gateName != "" {
		question = fmt.Sprintf("Gate %q requested human review", gateName)
	}
	if len(summaries) > 0 {
		question = question + ": " + strings.Join(summaries, "; ")
	}
	return question
}

// GateAttempt is one gate evaluation within a single revision attempt.
type GateAttempt struct {
	// AttemptNumber is the 1-based revision attempt index.
	AttemptNumber int `json:"attempt_number"`

	// GateName identifies which gate produced this result.
	GateName string `json:"gate_name"`

	// Disposition is "PASSED" or "FAILED".
	Disposition string `json:"disposition"`

	// Findings summarises each violation description.
	Findings []string `json:"findings"`
}

// buildEscalationEvent constructs an EscalationEvent from the current
// runtime state. It flattens gateHistory into per-gate GateAttempt records
// and attaches the original task spec and revision counters.
// Note: When multiple gates are evaluated per attempt, the resulting
// GateAttempt entries will share the same AttemptNumber. This is by design —
// each entry represents one gate's outcome within that attempt.
func (r *RunnerRuntime) buildEscalationEvent(reason string) EscalationEvent {
	r.mu.RLock()
	defer r.mu.RUnlock()

	var attempts []GateAttempt
	for i, run := range r.gateHistory {
		for _, gr := range run.Results {
			var findings []string
			for _, v := range gr.Violations {
				findings = append(findings, v.Description)
			}
			disp := "PASSED"
			if !gr.Passed {
				disp = "FAILED"
			}
			attempts = append(attempts, GateAttempt{
				AttemptNumber: i + 1,
				GateName:      gr.GateName,
				Disposition:   disp,
				Findings:      findings,
			})
		}
		// If a RunResult has no per-gate Results but has aggregated Violations,
		// still capture them.
		if len(run.Results) == 0 && len(run.Violations) > 0 {
			var findings []string
			for _, v := range run.Violations {
				findings = append(findings, v.Description)
			}
			disp := "PASSED"
			if !run.Accepted {
				disp = "FAILED"
			}
			attempts = append(attempts, GateAttempt{
				AttemptNumber: i + 1,
				GateName:      run.GateFamilyName,
				Disposition:   disp,
				Findings:      findings,
			})
		}
	}

	ev := EscalationEvent{
		TaskID:         r.lease.TaskID,
		Reason:         reason,
		GateHistory:    attempts,
		RevisionCount:  r.revisionBudget.Used(),
		RevisionBudget: r.lease.Contract.RevisionBudget,
		TaskSpec:       r.lease.TaskSpec,
		// Carry the engine and model of the escalated run on every escalation
		// event. A reader (e.g. a redispatch) can then put the original pair
		// back on the lease instead of re-deriving it or leaving it empty.
		Metadata: EngineModelMetadata(r.lease.RequiredEngine, r.lease.Contract.Model),
	}

	// Consult escalation checker for non-ENGINE_CRASH reasons when a checker
	// is configured. ENGINE_CRASH has no gate context to match policies against.
	if r.escalationChecker != nil && reason != "ENGINE_CRASH" {
		if gateName := lastFailedGateName(r.gateHistory); gateName != "" {
			if target, ok := r.escalationChecker.CheckEscalation(gateName, r.revisionBudget.Used(), r.lease.RequiredEngine); ok {
				ev.TargetEngine = target
			}
		}
	}

	return ev
}

// lastFailedGateName returns the name of the last gate that failed across
// all gate history entries. Returns empty string if no failed gate is found.
func lastFailedGateName(history []gate.RunResult) string {
	for i := len(history) - 1; i >= 0; i-- {
		run := history[i]
		// Check per-gate results first (most specific).
		for j := len(run.Results) - 1; j >= 0; j-- {
			if !run.Results[j].Passed {
				return run.Results[j].GateName
			}
		}
		// Fall back to the family name if the run was rejected but
		// has no per-gate results.
		if !run.Accepted && run.GateFamilyName != "" {
			return run.GateFamilyName
		}
	}
	return ""
}
