package process

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const validYAML = `
process:
  name: plugin-driven
  version: "1.0"
  description: "Full design-gated workflow"

states:
  - name: todo
    claimable: true
    claim_target: claimed
  - name: claimed
  - name: needs_design
    claimable: true
    claim_target: claimed
    executor_action: design
    prompt_template: |
      Design task {task_id} for project {project_name}.
    retry_prompt: |
      Revise the design using the findings below.
  - name: design_ready
    escalation_state: waiting_for_human
  - name: ready_for_implementation
    claimable: true
    claim_target: claimed
  - name: in_progress
    executor_action: implement
    escalation_state: waiting_for_human
  - name: waiting_for_human
    escalation_handler: waiting_for_human
  - name: completed
    terminal: true
    terminal_kind: success
    terminal_order: 0
  - name: cancelled
    terminal: true
    terminal_kind: failure
    terminal_order: 0
  - name: blocked

initial: todo

transitions:
  - from: todo
    to: [claimed, blocked]
  - from: claimed
    to: [in_progress, needs_design, todo, blocked]
  - from: in_progress
    to: [completed, waiting_for_human, blocked, todo]
  - from: needs_design
    to: [design_ready, claimed]
  - from: waiting_for_human
    to: [in_progress]
  - from: design_ready
    to: [ready_for_implementation, needs_design]
  - from: ready_for_implementation
    to: [claimed, todo]
  - from: blocked
    to: [todo]
  - from: completed
    to: [todo]
  - from: cancelled
    to: [todo]

universal_transitions: [cancelled]

gate_bindings:
  - transition: {from: design_ready, to: ready_for_implementation}
    gate: design_review
    auto: true
  - transition: {from: in_progress, to: completed}
    gate: code_review
    auto: false

preconditions:
  - transition: {from: claimed, to: in_progress}
    check: approved_design_if_required

gates:
  design_review:
    deterministic: [structural]
    stochastic: []
    dimensions:
      completeness: 0.30
      trade_off_analysis: 0.20
      actionability: 0.25
      task_alignment: 0.15
      depth: 0.10
    threshold: 0.70
  code_review:
    deterministic: [static]
    stochastic: []
    dimensions:
      security: 0.25
      code_quality: 0.25
      testing: 0.20
      best_practices: 0.20
      file_integrity: 0.10
    threshold: 0.70

hints:
  task.create: "Task created. Next: claim it."
  task.claim: "Task claimed. Log progress within {claim_timeout}."
  design_review.approved: "Design approved."

params:
  claim_timeout: 30m
  max_attempts: 3
  poison_task_escalation: true
`

func TestParseProcessYAML_ValidYAML(t *testing.T) {
	def, err := ParseProcessYAML([]byte(validYAML))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// Process metadata.
	if def.Name != "plugin-driven" {
		t.Errorf("Name = %q, want %q", def.Name, "plugin-driven")
	}
	if def.Version != "1.0" {
		t.Errorf("Version = %q, want %q", def.Version, "1.0")
	}
	if def.Description != "Full design-gated workflow" {
		t.Errorf("Description = %q, want full description", def.Description)
	}
}

func TestParseProcessYAML_States(t *testing.T) {
	def, err := ParseProcessYAML([]byte(validYAML))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(def.States) != 10 {
		t.Fatalf("States count = %d, want 10", len(def.States))
	}

	// Check a non-terminal state.
	todo, ok := def.States["todo"]
	if !ok {
		t.Fatal("missing state 'todo'")
	}
	if todo.Terminal {
		t.Error("state 'todo' should not be terminal")
	}

	// Check terminal states.
	for _, name := range []string{"completed", "cancelled"} {
		s, ok := def.States[name]
		if !ok {
			t.Errorf("missing state %q", name)
			continue
		}
		if !s.Terminal {
			t.Errorf("state %q should be terminal", name)
		}
	}
	if got := def.States["needs_design"].ExecutorAction; got != "design" {
		t.Errorf("needs_design.ExecutorAction = %q, want %q", got, "design")
	}
	if got := def.States["needs_design"].PromptTemplate; got != "Design task {task_id} for project {project_name}.\n" {
		t.Errorf("needs_design.PromptTemplate = %q, want %q", got, "Design task {task_id} for project {project_name}.\n")
	}
	if got := def.States["needs_design"].RetryPrompt; got != "Revise the design using the findings below.\n" {
		t.Errorf("needs_design.RetryPrompt = %q, want %q", got, "Revise the design using the findings below.\n")
	}
	if got := def.States["in_progress"].ExecutorAction; got != "implement" {
		t.Errorf("in_progress.ExecutorAction = %q, want %q", got, "implement")
	}
	if got := def.States["in_progress"].EscalationState; got != "waiting_for_human" {
		t.Errorf("in_progress.EscalationState = %q, want %q", got, "waiting_for_human")
	}
	if got := def.States["waiting_for_human"].EscalationHandler; got != "waiting_for_human" {
		t.Errorf("waiting_for_human.EscalationHandler = %q, want %q", got, "waiting_for_human")
	}

	if def.Initial != "todo" {
		t.Errorf("Initial = %q, want %q", def.Initial, "todo")
	}
}

func TestParseProcessYAML_StateBehaviorFieldsAreProcessDefined(t *testing.T) {
	def, err := ParseProcessYAML([]byte(validYAML))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	needsDesign := def.States["needs_design"]
	if needsDesign.PromptTemplate == "" {
		t.Fatal("expected needs_design prompt_template to be populated from YAML")
	}
	if needsDesign.RetryPrompt == "" {
		t.Fatal("expected needs_design retry_prompt to be populated from YAML")
	}
	if def.States["design_ready"].EscalationState == "" {
		t.Fatal("expected design_ready escalation_state to be populated from YAML")
	}

	waitingForHuman := def.States["waiting_for_human"]
	if waitingForHuman.EscalationHandler == "" {
		t.Fatal("expected waiting_for_human escalation_handler to be populated from YAML")
	}
}

func TestProcessDefinition_WorkStates(t *testing.T) {
	def, err := ParseProcessYAML([]byte(validYAML))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	workStates := def.WorkStates()
	if !workStates["needs_design"] {
		t.Error("expected needs_design to be a work state")
	}
	if !workStates["in_progress"] {
		t.Error("expected in_progress to be a work state")
	}
	if workStates["design_ready"] {
		t.Error("expected design_ready to not be a work state")
	}
}

func TestProcessDefinition_WorkStates_OnlyExplicitExecutorAction(t *testing.T) {
	// States without executor_action must NOT be counted as work states,
	// even if their names happen to match former domain state names.
	// The legacy name-based fallback (in_progress/needs_design) was removed in R2.5.
	def, err := ParseProcessYAML([]byte(`
process:
  name: explicit-only
  version: "1.0"

states:
  - name: open
  - name: working
    executor_action: run
  - name: done
    terminal: true
    terminal_kind: success

initial: open

transitions:
  - from: open
    to: [working]
  - from: working
    to: [done]
`))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	workStates := def.WorkStates()
	if !workStates["working"] {
		t.Fatal("expected working to be a work state (has executor_action)")
	}
	if workStates["open"] {
		t.Fatal("expected open to not be a work state (no executor_action)")
	}
	if workStates["done"] {
		t.Fatal("expected done to not be a work state (no executor_action)")
	}
}

func TestParseProcessYAML_Transitions(t *testing.T) {
	def, err := ParseProcessYAML([]byte(validYAML))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(def.Transitions) != 10 {
		t.Fatalf("Transitions count = %d, want 10", len(def.Transitions))
	}

	todoTargets := def.Transitions["todo"]
	if len(todoTargets) != 2 {
		t.Fatalf("todo transitions = %d, want 2", len(todoTargets))
	}
	if todoTargets[0] != "claimed" || todoTargets[1] != "blocked" {
		t.Errorf("todo transitions = %v, want [claimed blocked]", todoTargets)
	}

	claimedTargets := def.Transitions["claimed"]
	if len(claimedTargets) != 4 {
		t.Errorf("claimed transitions = %d, want 4", len(claimedTargets))
	}
}

func TestParseProcessYAML_UniversalTransitions(t *testing.T) {
	def, err := ParseProcessYAML([]byte(validYAML))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(def.Universal) != 1 {
		t.Fatalf("Universal count = %d, want 1", len(def.Universal))
	}
	if def.Universal[0] != "cancelled" {
		t.Errorf("Universal[0] = %q, want %q", def.Universal[0], "cancelled")
	}
}

func TestParseProcessYAML_GateBindings(t *testing.T) {
	def, err := ParseProcessYAML([]byte(validYAML))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(def.GateBindings) != 2 {
		t.Fatalf("GateBindings count = %d, want 2", len(def.GateBindings))
	}

	gb0 := def.GateBindings[0]
	if gb0.From != "design_ready" || gb0.To != "ready_for_implementation" {
		t.Errorf("GateBinding[0] transition = %s->%s, want design_ready->ready_for_implementation", gb0.From, gb0.To)
	}
	if gb0.Gate != "design_review" {
		t.Errorf("GateBinding[0] gate = %q, want %q", gb0.Gate, "design_review")
	}
	if !gb0.Auto {
		t.Error("GateBinding[0] auto should be true")
	}

	gb1 := def.GateBindings[1]
	if gb1.From != "in_progress" || gb1.To != "completed" {
		t.Errorf("GateBinding[1] transition = %s->%s, want in_progress->completed", gb1.From, gb1.To)
	}
	if gb1.Gate != "code_review" {
		t.Errorf("GateBinding[1] gate = %q, want %q", gb1.Gate, "code_review")
	}
	if gb1.Auto {
		t.Error("GateBinding[1] auto should be false")
	}
}

func TestParseProcessYAML_Preconditions(t *testing.T) {
	def, err := ParseProcessYAML([]byte(validYAML))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(def.Preconditions) != 1 {
		t.Fatalf("Preconditions count = %d, want 1", len(def.Preconditions))
	}

	pc := def.Preconditions[0]
	if pc.From != "claimed" || pc.To != "in_progress" {
		t.Errorf("Precondition transition = %s->%s, want claimed->in_progress", pc.From, pc.To)
	}
	if pc.Check != "approved_design_if_required" {
		t.Errorf("Precondition check = %q, want %q", pc.Check, "approved_design_if_required")
	}
}

func TestParseProcessYAML_Gates(t *testing.T) {
	def, err := ParseProcessYAML([]byte(validYAML))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(def.Gates) != 2 {
		t.Fatalf("Gates count = %d, want 2", len(def.Gates))
	}

	dr, ok := def.Gates["design_review"]
	if !ok {
		t.Fatal("missing gate 'design_review'")
	}
	if len(dr.Deterministic) != 1 || dr.Deterministic[0] != "structural" {
		t.Errorf("design_review deterministic = %v, want [structural]", dr.Deterministic)
	}
	if len(dr.Stochastic) != 0 {
		t.Errorf("design_review stochastic = %v, want empty", dr.Stochastic)
	}
	if dr.Threshold != 0.70 {
		t.Errorf("design_review threshold = %f, want 0.70", dr.Threshold)
	}
	if len(dr.Dimensions) != 5 {
		t.Errorf("design_review dimensions count = %d, want 5", len(dr.Dimensions))
	}
	if dr.Dimensions["completeness"] != 0.30 {
		t.Errorf("design_review completeness = %f, want 0.30", dr.Dimensions["completeness"])
	}

	cr, ok := def.Gates["code_review"]
	if !ok {
		t.Fatal("missing gate 'code_review'")
	}
	if cr.Threshold != 0.70 {
		t.Errorf("code_review threshold = %f, want 0.70", cr.Threshold)
	}
	if len(cr.Dimensions) != 5 {
		t.Errorf("code_review dimensions count = %d, want 5", len(cr.Dimensions))
	}
}

func TestParseProcessYAML_Hints(t *testing.T) {
	def, err := ParseProcessYAML([]byte(validYAML))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(def.Hints) != 3 {
		t.Fatalf("Hints count = %d, want 3", len(def.Hints))
	}
	if def.Hints["task.create"] != "Task created. Next: claim it." {
		t.Errorf("Hints[task.create] = %q", def.Hints["task.create"])
	}
}

func TestParseProcessYAML_Params(t *testing.T) {
	def, err := ParseProcessYAML([]byte(validYAML))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if def.Params.ClaimTimeout != 30*time.Minute {
		t.Errorf("ClaimTimeout = %v, want 30m", def.Params.ClaimTimeout)
	}
	if def.Params.MaxAttempts != 3 {
		t.Errorf("MaxAttempts = %d, want 3", def.Params.MaxAttempts)
	}
	if !def.Params.PoisonTaskEscalation {
		t.Error("PoisonTaskEscalation should be true")
	}
}

func TestParseProcessYAML_DuplicateStateName(t *testing.T) {
	yaml := `
process:
  name: test
states:
  - name: open
  - name: open
initial: open
transitions: []
`
	_, err := ParseProcessYAML([]byte(yaml))
	if err == nil {
		t.Fatal("expected error for duplicate state name, got nil")
	}
	if !strings.Contains(err.Error(), "duplicate state name") {
		t.Fatalf("expected 'duplicate state name' in error, got: %v", err)
	}
}

func TestParseProcessYAML_DuplicateTransitionFrom(t *testing.T) {
	yaml := `
process:
  name: test
states:
  - name: open
  - name: closed
    terminal: true
    terminal_kind: success
initial: open
transitions:
  - from: open
    to: [closed]
  - from: open
    to: [closed]
`
	_, err := ParseProcessYAML([]byte(yaml))
	if err == nil {
		t.Fatal("expected error for duplicate transition from state, got nil")
	}
	if !strings.Contains(err.Error(), "duplicate transition from state") {
		t.Fatalf("expected 'duplicate transition from state' in error, got: %v", err)
	}
}

func TestParseProcessYAML_NegativeMaxAttempts(t *testing.T) {
	yaml := `
process:
  name: test
states:
  - name: open
initial: open
transitions: []
params:
  max_attempts: -1
`
	_, err := ParseProcessYAML([]byte(yaml))
	if err == nil {
		t.Fatal("expected error for negative max_attempts, got nil")
	}
	if !strings.Contains(err.Error(), "max_attempts must be non-negative") {
		t.Fatalf("expected 'max_attempts must be non-negative' in error, got: %v", err)
	}
}

func TestParseProcessYAML_InvalidYAML(t *testing.T) {
	_, err := ParseProcessYAML([]byte("{{invalid yaml"))
	if err == nil {
		t.Fatal("expected error for invalid YAML, got nil")
	}
}

func TestParseProcessYAML_EmptyInput(t *testing.T) {
	_, err := ParseProcessYAML([]byte(""))
	if err == nil {
		t.Fatal("expected error for empty input, got nil")
	}
}

func TestParseProcessYAML_EmptyDocument(t *testing.T) {
	_, err := ParseProcessYAML([]byte("---\n"))
	if err == nil {
		t.Fatal("expected error for empty document, got nil")
	}
}

func TestParseProcessYAML_MissingInitialState(t *testing.T) {
	yaml := `
process:
  name: test
states:
  - name: open
transitions: []
`
	_, err := ParseProcessYAML([]byte(yaml))
	if err == nil {
		t.Fatal("expected error for missing initial state, got nil")
	}
	if !strings.Contains(err.Error(), "missing initial state") {
		t.Fatalf("expected 'missing initial state' in error, got: %v", err)
	}
}

func TestParseProcessYAML_EmptyTransitionFrom(t *testing.T) {
	yaml := `
process:
  name: test
states:
  - name: open
  - name: closed
    terminal: true
    terminal_kind: success
initial: open
transitions:
  - from: ""
    to: [closed]
`
	_, err := ParseProcessYAML([]byte(yaml))
	if err == nil {
		t.Fatal("expected error for empty transition from, got nil")
	}
	if !strings.Contains(err.Error(), "empty") {
		t.Fatalf("expected 'empty' in error, got: %v", err)
	}
}

func TestParseProcessYAML_MissingProcessName(t *testing.T) {
	yaml := `
process:
  version: "1.0"
states:
  - name: todo
initial: todo
transitions: []
`
	_, err := ParseProcessYAML([]byte(yaml))
	if err == nil {
		t.Fatal("expected error for missing process name, got nil")
	}
}

func TestParseProcessYAML_InvalidClaimTimeout(t *testing.T) {
	yaml := `
process:
  name: test
states:
  - name: todo
initial: todo
transitions: []
params:
  claim_timeout: "not-a-duration"
`
	_, err := ParseProcessYAML([]byte(yaml))
	if err == nil {
		t.Fatal("expected error for invalid claim_timeout, got nil")
	}
}

func TestParseProcessYAML_MinimalValid(t *testing.T) {
	yaml := `
process:
  name: minimal
states:
  - name: open
initial: open
transitions: []
`
	def, err := ParseProcessYAML([]byte(yaml))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if def.Name != "minimal" {
		t.Errorf("Name = %q, want %q", def.Name, "minimal")
	}
	if len(def.States) != 1 {
		t.Errorf("States count = %d, want 1", len(def.States))
	}
	if def.Params.ClaimTimeout != 0 {
		t.Errorf("ClaimTimeout = %v, want 0 (unset)", def.Params.ClaimTimeout)
	}
}

func TestParseProcessYAML_ClaimTimeoutDuration(t *testing.T) {
	tests := []struct {
		timeout  string
		expected time.Duration
	}{
		{"30m", 30 * time.Minute},
		{"1h", time.Hour},
		{"90s", 90 * time.Second},
		{"1h30m", time.Hour + 30*time.Minute},
	}

	for _, tt := range tests {
		t.Run(tt.timeout, func(t *testing.T) {
			yaml := `
process:
  name: test
states:
  - name: todo
initial: todo
transitions: []
params:
  claim_timeout: ` + tt.timeout + `
`
			def, err := ParseProcessYAML([]byte(yaml))
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if def.Params.ClaimTimeout != tt.expected {
				t.Errorf("ClaimTimeout = %v, want %v", def.Params.ClaimTimeout, tt.expected)
			}
		})
	}
}

func TestParseProcessYAML_Escalations(t *testing.T) {
	yaml := `
process:
  name: test-escalation
  version: "1.0"
states:
  - name: todo
  - name: in_progress
  - name: completed
    terminal: true
    terminal_kind: success
initial: todo
transitions:
  - from: todo
    to: [in_progress]
  - from: in_progress
    to: [completed]

escalation:
  - gate: code_review
    after_attempts: 3
    need: debugging
    strategy: different_engine
    message: "Multiple revision attempts failed. Dispatching to a different engine."
  - gate: code_review
    after_attempts: 5
    need: deep_analysis
    strategy: matching_strength
    message: "Persistent failure. Escalating to strongest available engine."
  - gate: design_review
    after_attempts: 2
    need: architecture
    strategy: verification
    message: ""
`
	def, err := ParseProcessYAML([]byte(yaml))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(def.Escalations) != 3 {
		t.Fatalf("Escalations count = %d, want 3", len(def.Escalations))
	}

	ep0 := def.Escalations[0]
	if ep0.Gate != "code_review" {
		t.Errorf("Escalation[0].Gate = %q, want %q", ep0.Gate, "code_review")
	}
	if ep0.AfterAttempts != 3 {
		t.Errorf("Escalation[0].AfterAttempts = %d, want 3", ep0.AfterAttempts)
	}
	if ep0.Need != "debugging" {
		t.Errorf("Escalation[0].Need = %q, want %q", ep0.Need, "debugging")
	}
	if ep0.Strategy != "different_engine" {
		t.Errorf("Escalation[0].Strategy = %q, want %q", ep0.Strategy, "different_engine")
	}
	if ep0.Message != "Multiple revision attempts failed. Dispatching to a different engine." {
		t.Errorf("Escalation[0].Message = %q", ep0.Message)
	}

	ep1 := def.Escalations[1]
	if ep1.AfterAttempts != 5 {
		t.Errorf("Escalation[1].AfterAttempts = %d, want 5", ep1.AfterAttempts)
	}
	if ep1.Strategy != "matching_strength" {
		t.Errorf("Escalation[1].Strategy = %q, want %q", ep1.Strategy, "matching_strength")
	}

	ep2 := def.Escalations[2]
	if ep2.Gate != "design_review" {
		t.Errorf("Escalation[2].Gate = %q, want %q", ep2.Gate, "design_review")
	}
	if ep2.Strategy != "verification" {
		t.Errorf("Escalation[2].Strategy = %q, want %q", ep2.Strategy, "verification")
	}
	if ep2.Message != "" {
		t.Errorf("Escalation[2].Message = %q, want empty", ep2.Message)
	}
}

func TestParseProcessYAML_NoEscalation(t *testing.T) {
	// The validYAML constant has no escalation section.
	// This test confirms backward compatibility and non-nil empty slice.
	def, err := ParseProcessYAML([]byte(validYAML))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if def.Escalations == nil {
		t.Fatal("Escalations should be non-nil (empty slice), got nil")
	}
	if len(def.Escalations) != 0 {
		t.Errorf("Escalations count = %d, want 0", len(def.Escalations))
	}
}

func TestParseProcessYAML_EscalationValidation(t *testing.T) {
	base := func(escalation string) string {
		return `
process:
  name: test
states:
  - name: open
initial: open
transitions: []
escalation:
` + escalation
	}

	tests := []struct {
		name      string
		yaml      string
		wantError string
	}{
		{
			name: "empty gate",
			yaml: base(`
  - gate: ""
    after_attempts: 3
    need: debugging
    strategy: different_engine`),
			wantError: "empty gate",
		},
		{
			name: "zero after_attempts",
			yaml: base(`
  - gate: code_review
    after_attempts: 0
    need: debugging
    strategy: different_engine`),
			wantError: "invalid after_attempts",
		},
		{
			name: "negative after_attempts",
			yaml: base(`
  - gate: code_review
    after_attempts: -1
    need: debugging
    strategy: different_engine`),
			wantError: "invalid after_attempts",
		},
		{
			name: "empty need",
			yaml: base(`
  - gate: code_review
    after_attempts: 3
    need: ""
    strategy: different_engine`),
			wantError: "empty need",
		},
		{
			name: "invalid strategy",
			yaml: base(`
  - gate: code_review
    after_attempts: 3
    need: debugging
    strategy: invalid_strategy`),
			wantError: "invalid strategy",
		},
		{
			name: "duplicate gate and after_attempts",
			yaml: base(`
  - gate: code_review
    after_attempts: 3
    need: debugging
    strategy: different_engine
  - gate: code_review
    after_attempts: 3
    need: analysis
    strategy: matching_strength`),
			wantError: "duplicate escalation policy",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := ParseProcessYAML([]byte(tt.yaml))
			if err == nil {
				t.Fatal("expected error, got nil")
			}
			if !strings.Contains(err.Error(), tt.wantError) {
				t.Errorf("error = %q, want to contain %q", err.Error(), tt.wantError)
			}
		})
	}
}

func TestParseDefaultWorkflow(t *testing.T) {
	// The fixture is a copy of the weft-local plugin's default workflow, kept
	// in core's own testdata so this test does not read another module's tree
	// and passes with core checked out alone. It is a parser fixture, NOT a
	// shipped workflow: the loader does not read it.
	yamlPath := filepath.Join("testdata", "default-workflow.yaml")

	data, err := os.ReadFile(yamlPath)
	if err != nil {
		t.Fatalf("failed to read workflow YAML: %v", err)
	}

	def, err := ParseProcessYAML(data)
	if err != nil {
		t.Fatalf("ParseProcessYAML failed: %v", err)
	}

	// Validate the definition passes structural validation.
	if err := validate(def); err != nil {
		t.Fatalf("validate failed: %v", err)
	}

	// Must have at least 4 stages.
	if len(def.States) < 4 {
		t.Errorf("States count = %d, want at least 4", len(def.States))
	}

	// Initial state must be "todo".
	if def.Initial != "todo" {
		t.Errorf("Initial = %q, want %q", def.Initial, "todo")
	}

	// All transition targets must reference declared states.
	for from, targets := range def.Transitions {
		if _, ok := def.States[from]; !ok {
			t.Errorf("transition from undeclared state %q", from)
		}
		for _, to := range targets {
			if _, ok := def.States[to]; !ok {
				t.Errorf("transition to undeclared state %q (from %q)", to, from)
			}
		}
	}

	// Gate binding states must be declared.
	for _, gb := range def.GateBindings {
		if _, ok := def.States[gb.From]; !ok {
			t.Errorf("gate binding from undeclared state %q", gb.From)
		}
		if _, ok := def.States[gb.To]; !ok {
			t.Errorf("gate binding to undeclared state %q", gb.To)
		}
		if _, ok := def.Gates[gb.Gate]; !ok {
			t.Errorf("gate binding references undeclared gate %q", gb.Gate)
		}
	}

	// Must have at least one terminal state.
	hasTerminal := false
	for _, s := range def.States {
		if s.Terminal {
			hasTerminal = true
			break
		}
	}
	if !hasTerminal {
		t.Error("no terminal state found")
	}

	// Verify expected states are present.
	for _, name := range []string{"todo", "claimed", "needs_design", "design_ready",
		"ready_for_implementation", "in_progress", "completed", "cancelled", "blocked"} {
		if _, ok := def.States[name]; !ok {
			t.Errorf("missing expected state %q", name)
		}
	}
}

func TestClaimableStates_ReadsDeclaredMetadata(t *testing.T) {
	// Claimable eligibility is read from the declared State.Claimable flag,
	// NOT inferred from a transition edge to a hardcoded "claimed" state.
	def := &ProcessDefinition{
		Initial: "todo",
		States: map[string]State{
			"todo":                     {Name: "todo", Claimable: true, ClaimTarget: "claimed"},
			"claimed":                  {Name: "claimed"},
			"needs_design":             {Name: "needs_design", Claimable: true, ClaimTarget: "claimed"},
			"ready_for_implementation": {Name: "ready_for_implementation", Claimable: true, ClaimTarget: "claimed"},
			"in_progress":              {Name: "in_progress"},
			"completed":                {Name: "completed", Terminal: true, TerminalKind: TerminalKindSuccess},
		},
	}

	claimable := def.ClaimableStates()

	for _, s := range []string{"todo", "needs_design", "ready_for_implementation"} {
		if !claimable[s] {
			t.Errorf("expected %q to be claimable (declared claimable: true)", s)
		}
	}
	// "claimed" itself, in_progress, and completed are NOT declared claimable —
	// note "claimed" is no longer special-cased by name.
	for _, s := range []string{"in_progress", "completed", "claimed"} {
		if claimable[s] {
			t.Errorf("expected %q to NOT be claimable (no claimable metadata)", s)
		}
	}
}

// TestClaimableStates_NoNameInference proves that a state literally named
// "claimed" carries no special meaning absent declared metadata, and that the
// initial state is NOT auto-claimable by fallback. Both behaviors existed under
// the old name-inference implementation and were removed in R2.5.
func TestClaimableStates_NoNameInference(t *testing.T) {
	def := &ProcessDefinition{
		Initial: "todo",
		States: map[string]State{
			// A state literally named "claimed" with an inbound edge from todo.
			"todo":    {Name: "todo"},
			"claimed": {Name: "claimed"},
		},
		Transitions: map[string][]string{
			"todo": {"claimed"},
		},
	}

	claimable := def.ClaimableStates()

	if len(claimable) != 0 {
		t.Fatalf("expected NO claimable states without declared metadata, got %v", claimable)
	}
	// Specifically: the old logic would have marked "todo" claimable because it
	// has an edge to a state named "claimed". The new logic must not.
	if claimable["todo"] {
		t.Error("name inference leak: \"todo\" claimable solely because of edge to a state named \"claimed\"")
	}
	// And the old fallback would have marked the initial state claimable.
	if claimable[def.Initial] {
		t.Error("fallback leak: initial state claimable without declared metadata")
	}
}

// TestClaimableStates_NonDomainVocab proves claim eligibility works with state
// names that share NO vocabulary with prior domain lifecycles — the metadata, not the
// name, is authoritative.
func TestClaimableStates_NonDomainVocab(t *testing.T) {
	def := &ProcessDefinition{
		Initial: "open",
		States: map[string]State{
			"open":    {Name: "open", Claimable: true, ClaimTarget: "grabbed"},
			"grabbed": {Name: "grabbed"},
			"working": {Name: "working"},
			"shipped": {Name: "shipped", Terminal: true, TerminalKind: TerminalKindSuccess},
		},
	}

	claimable := def.ClaimableStates()

	if !claimable["open"] {
		t.Error("expected \"open\" to be claimable (declared claimable: true)")
	}
	for _, s := range []string{"grabbed", "working", "shipped"} {
		if claimable[s] {
			t.Errorf("expected %q to NOT be claimable", s)
		}
	}
}

// TestTerminalStates_ReadsDeclaredMetadata proves success-before-failure
// ordering and TerminalOrder tie-breaking come from declared metadata, using
// NON-domain state names so no name switch could possibly classify them. Under
// the old implementation, "scrapped"/"shipped" would all be classified
// success-like (none match cancelled/failed/error/aborted) — this test would
// fail if name inference were still in place, because "scrapped" is declared
// failure-kind here.
func TestTerminalStates_ReadsDeclaredMetadata(t *testing.T) {
	def := &ProcessDefinition{
		States: map[string]State{
			"open":     {Name: "open"},
			"shipped":  {Name: "shipped", Terminal: true, TerminalKind: TerminalKindSuccess, TerminalOrder: 0},
			"archived": {Name: "archived", Terminal: true, TerminalKind: TerminalKindSuccess, TerminalOrder: 1},
			"scrapped": {Name: "scrapped", Terminal: true, TerminalKind: TerminalKindFailure, TerminalOrder: 0},
		},
	}

	got := def.TerminalStates()
	want := []string{"shipped", "archived", "scrapped"} // success(order 0,1) then failure
	if len(got) != len(want) {
		t.Fatalf("TerminalStates() = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("TerminalStates()[%d] = %q, want %q (full: %v)", i, got[i], want[i], got)
		}
	}
}

// TestTerminalStates_NoNameInference proves a terminal state literally named
// "cancelled" is classified by its DECLARED terminal_kind, not by its name. The
// old switch hardcoded "cancelled" as failure; here we declare it success and
// assert it sorts as success.
func TestTerminalStates_NoNameInference(t *testing.T) {
	def := &ProcessDefinition{
		States: map[string]State{
			// "cancelled" declared as SUCCESS — opposite of the old name switch.
			"cancelled": {Name: "cancelled", Terminal: true, TerminalKind: TerminalKindSuccess, TerminalOrder: 0},
			// "promoted" declared as FAILURE — a name the old switch would have
			// treated as success.
			"promoted": {Name: "promoted", Terminal: true, TerminalKind: TerminalKindFailure, TerminalOrder: 0},
		},
	}

	got := def.TerminalStates()
	want := []string{"cancelled", "promoted"} // success("cancelled") before failure("promoted")
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("TerminalStates() = %v, want %v (declared kind must override name)", got, want)
	}
}
