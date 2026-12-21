package worker

import (
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/process"
)

func TestEscalationQuestionTemplate_PrefersHandlerHint(t *testing.T) {
	def := &process.ProcessDefinition{
		States: map[string]process.State{
			"awaiting_input": {Name: "awaiting_input", EscalationHandler: "operator_input"},
		},
		Hints: map[string]string{
			"escalation_handler.operator_input": "handler hint",
		},
	}

	if def.Hints["escalation_handler."+stateEscalationHandler(def, "awaiting_input")] != "handler hint" {
		t.Fatal("engine hint unavailable")
	}
	if got := stateEscalationHandler(def, "awaiting_input"); got != "operator_input" {
		t.Fatalf("stateEscalationHandler() = %q, want %q", got, "operator_input")
	}
}

func TestEscalationQuestionTemplate_EmptyWithoutHandler(t *testing.T) {
	def := &process.ProcessDefinition{
		States: map[string]process.State{
			"awaiting_input": {Name: "awaiting_input"},
		},
	}

	if got := stateEscalationHandler(def, "awaiting_input"); got != "" {
		t.Fatalf("stateEscalationHandler() = %q, want empty string", got)
	}
}

func TestInterpolateStatePrompt_UsesGenericTemplateVars(t *testing.T) {
	lease := &executor.TaskLease{LeaseGeneration: "1", LeaseTimeout: time.Minute, TaskID: "task-123"}
	workspace := &executor.Workspace{RootDir: "/tmp/project-alpha"}

	got := interpolateStatePrompt(
		"Task {task_id} in {project_name} at {worktree_path}.",
		lease,
		workspace,
	)

	want := "Task task-123 in project-alpha at /tmp/project-alpha."
	if got != want {
		t.Fatalf("interpolateStatePrompt() = %q, want %q", got, want)
	}
}

func TestBuildStateEscalationQuestion_InterpolatesStateAndHandler(t *testing.T) {
	def := &process.ProcessDefinition{
		States: map[string]process.State{
			"awaiting_input": {Name: "awaiting_input", EscalationHandler: "operator_input"},
		},
		Hints: map[string]string{
			"escalation_handler.operator_input": "State {workflow_state} using {escalation_handler} for task {task_id} in {worktree_path}.",
		},
	}
	lease := &executor.TaskLease{LeaseGeneration: "1", LeaseTimeout: time.Minute, TaskID: "task-123"}
	workspace := &executor.Workspace{RootDir: "/tmp/project-alpha"}

	got := interpolateHint(def.Hints["escalation_handler.operator_input"], buildStateTemplateVars(lease, workspace, "awaiting_input", stateEscalationHandler(def, "awaiting_input")))
	want := "State awaiting_input using operator_input for task task-123 in /tmp/project-alpha."
	if got != want {
		t.Fatalf("buildStateEscalationQuestion() = %q, want %q", got, want)
	}
}

func TestFindRetryPrompt_PrefersGateStatePrompt(t *testing.T) {
	def := &process.ProcessDefinition{
		States: map[string]process.State{
			"implementing": {Name: "implementing", RetryPrompt: "work-state prompt"},
			"reviewing":    {Name: "reviewing", RetryPrompt: "gate-state prompt"},
		},
	}

	if got := findRetryPrompt(def, "implementing", "reviewing"); got != "gate-state prompt" {
		t.Fatalf("findRetryPrompt() = %q, want %q", got, "gate-state prompt")
	}
}

func TestFindRetryPrompt_FallsBackToWorkStatePrompt(t *testing.T) {
	def := &process.ProcessDefinition{
		States: map[string]process.State{
			"implementing": {Name: "implementing", RetryPrompt: "work-state prompt"},
			"reviewing":    {Name: "reviewing"},
		},
	}

	if got := findRetryPrompt(def, "implementing", "reviewing"); got != "work-state prompt" {
		t.Fatalf("findRetryPrompt() = %q, want %q", got, "work-state prompt")
	}
}

func TestFindFirstTerminal_UsesProcessTerminalOrdering(t *testing.T) {
	// Classification comes from declared terminal_kind metadata, not the state
	// name: "shipped" is success-kind and "failed" is failure-kind, so the
	// success terminal sorts first regardless of alphabetical name order.
	def := &process.ProcessDefinition{
		States: map[string]process.State{
			"failed":  {Name: "failed", Terminal: true, TerminalKind: process.TerminalKindFailure},
			"shipped": {Name: "shipped", Terminal: true, TerminalKind: process.TerminalKindSuccess},
			"working": {Name: "working"},
		},
	}

	if got := findFirstTerminal(def); got != "shipped" {
		t.Fatalf("findFirstTerminal() = %q, want %q", got, "shipped")
	}
}

func TestFindEscalationState_PrefersCandidateWithHandler(t *testing.T) {
	def := &process.ProcessDefinition{
		States: map[string]process.State{
			"reviewing":       {Name: "reviewing", EscalationHandler: "review_input"},
			"waiting_human":   {Name: "waiting_human", EscalationHandler: "operator_input"},
			"ready_to_review": {Name: "ready_to_review"},
		},
		Transitions: map[string][]string{
			"ready_to_review": {"waiting_human"},
		},
	}

	state, handler := findEscalationState(def, "reviewing", "ready_to_review")
	if state != "reviewing" || handler != "review_input" {
		t.Fatalf("findEscalationState() = (%q, %q), want (%q, %q)", state, handler, "reviewing", "review_input")
	}
}

func TestFindEscalationState_FollowsDeclaredTransition(t *testing.T) {
	def := &process.ProcessDefinition{
		States: map[string]process.State{
			"in_progress":       {Name: "in_progress", EscalationState: "waiting_for_human"},
			"verified":          {Name: "verified"},
			"waiting_for_human": {Name: "waiting_for_human", EscalationHandler: "waiting_for_human"},
		},
		Transitions: map[string][]string{
			"in_progress": {"verified"},
			"verified":    {"waiting_for_human"},
		},
	}

	state, handler := findEscalationState(def, "in_progress", "verified")
	if state != "waiting_for_human" || handler != "waiting_for_human" {
		t.Fatalf("findEscalationState() = (%q, %q), want (%q, %q)", state, handler, "waiting_for_human", "waiting_for_human")
	}
}

func TestFindEscalationState_UsesDirectTransitionOnly(t *testing.T) {
	def := &process.ProcessDefinition{
		States: map[string]process.State{
			"in_progress":       {Name: "in_progress"},
			"verified":          {Name: "verified"},
			"reviewing":         {Name: "reviewing"},
			"waiting_for_human": {Name: "waiting_for_human", EscalationHandler: "waiting_for_human"},
		},
		Transitions: map[string][]string{
			"in_progress": {"verified"},
			"verified":    {"reviewing"},
			"reviewing":   {"waiting_for_human"},
		},
	}

	state, handler := findEscalationState(def, "in_progress")
	if state != "" || handler != "" {
		t.Fatalf("findEscalationState() = (%q, %q), want empty result", state, handler)
	}
}

func TestFindEscalationState_EmptyWhenNoHandlerDefined(t *testing.T) {
	def := &process.ProcessDefinition{
		States: map[string]process.State{
			"in_progress": {Name: "in_progress"},
			"verified":    {Name: "verified"},
		},
		Transitions: map[string][]string{
			"in_progress": {"verified"},
		},
	}

	state, handler := findEscalationState(def, "in_progress", "verified")
	if state != "" || handler != "" {
		t.Fatalf("findEscalationState() = (%q, %q), want empty result", state, handler)
	}
}
