package process

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

const validYAML = `
process:
  name: software-engineering
  version: "1.0"
  description: "Full design-gated software engineering workflow"

states:
  - name: todo
  - name: claimed
  - name: needs_design
    executor_action: design
    prompt_template: |
      Design task {task_id} for project {project_name}.
    retry_prompt: |
      Revise the design using the findings below.
  - name: design_ready
    escalation_state: waiting_for_human
  - name: ready_for_implementation
  - name: in_progress
    executor_action: implement
    escalation_state: waiting_for_human
  - name: waiting_for_human
    escalation_handler: waiting_for_human
  - name: completed
    terminal: true
    terminal_kind: success
  - name: cancelled
    terminal: true
    terminal_kind: failure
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
	if def.Name != "software-engineering" {
		t.Errorf("Name = %q, want %q", def.Name, "software-engineering")
	}
	if def.Version != "1.0" {
		t.Errorf("Version = %q, want %q", def.Version, "1.0")
	}
	if def.Description != "Full design-gated software engineering workflow" {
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
		t.Errorf("needs_design.PromptTemplate = %q", got)
	}
	if got := def.States["needs_design"].RetryPrompt; got != "Revise the design using the findings below.\n" {
		t.Errorf("needs_design.RetryPrompt = %q", got)
	}
	if got := def.States["waiting_for_human"].EscalationHandler; got != "waiting_for_human" {
		t.Errorf("waiting_for_human.EscalationHandler = %q, want %q", got, "waiting_for_human")
	}

	if def.Initial != "todo" {
		t.Errorf("Initial = %q, want %q", def.Initial, "todo")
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

	inProgressTargets := def.Transitions["in_progress"]
	if len(inProgressTargets) != 4 {
		t.Fatalf("in_progress transitions = %d, want 4", len(inProgressTargets))
	}
	if inProgressTargets[1] != "waiting_for_human" {
		t.Errorf("in_progress transitions = %v, want waiting_for_human as second target", inProgressTargets)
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

func TestParseSDLCWorkflow(t *testing.T) {
	// Locate the repo root relative to this test file.
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot determine test file path")
	}
	repoRoot := filepath.Join(filepath.Dir(thisFile), "..", "..")
	yamlPath := filepath.Join(repoRoot, "plugins", "weft-local", "workflows", "default.yaml")

	data, err := os.ReadFile(yamlPath)
	if err != nil {
		t.Fatalf("failed to read SDLC workflow YAML: %v", err)
	}

	// Parse and validate the definition passes structural validation.
	def, err := ParseAndValidate(data, "weft-local default.yaml (test)")
	if err != nil {
		t.Fatalf("ParseAndValidate failed: %v", err)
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
	// Claim eligibility comes from declared State.Claimable metadata via the
	// re-exported core/process type — no name inference from a "claimed" state.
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
			t.Errorf("expected %q to be claimable", s)
		}
	}
	for _, s := range []string{"in_progress", "completed", "claimed"} {
		if claimable[s] {
			t.Errorf("expected %q to NOT be claimable", s)
		}
	}
}

func TestClaimableStates_NoNameInference(t *testing.T) {
	// A state literally named "claimed" with an inbound edge confers no special
	// claim eligibility absent declared metadata.
	def := &ProcessDefinition{
		Initial: "todo",
		States: map[string]State{
			"todo":    {Name: "todo"},
			"claimed": {Name: "claimed"},
		},
		Transitions: map[string][]string{
			"todo": {"claimed"},
		},
	}

	if claimable := def.ClaimableStates(); len(claimable) != 0 {
		t.Fatalf("expected no claimable states without declared metadata, got %v", claimable)
	}
}
