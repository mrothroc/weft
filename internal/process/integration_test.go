package process

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// processYAML is a full software-engineering process definition used to verify
// explicit transitions plus terminal-aware universal transitions.
const processYAML = `process:
  name: software-engineering
  version: "1.0"
  description: "Full workflow"
states:
  - name: todo
  - name: claimed
  - name: needs_design
  - name: design_ready
  - name: ready_for_implementation
  - name: in_progress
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
    to: [claimed, needs_design, blocked]
  - from: claimed
    to: [in_progress, todo, blocked]
  - from: in_progress
    to: [completed, blocked, todo]
  - from: needs_design
    to: [design_ready, claimed]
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
gate_bindings: []
preconditions: []
gates: {}
hints: {}
params:
  claim_timeout: 30m
  max_attempts: 3
  poison_task_escalation: false
`

// TestTransitionMatrix exhaustively verifies every (from, to) pair across all
// 9 states. Explicit reopen edges from terminal states remain valid, while
// universal edges are installed only from non-terminal states.
func TestTransitionMatrix(t *testing.T) {
	// Set up temp dir with .weft/process.yaml
	tmpDir := t.TempDir()
	weftDir := filepath.Join(tmpDir, ".weft")
	if err := os.MkdirAll(weftDir, 0o755); err != nil {
		t.Fatalf("create .weft dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(weftDir, "process.yaml"), []byte(processYAML), 0o644); err != nil {
		t.Fatalf("write process.yaml: %v", err)
	}

	// Load the process definition and create the state machine.
	def, err := Load(context.Background(), tmpDir, "")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	sm := NewStateMachine(def)

	// All 9 states in the workflow.
	states := []string{
		"todo", "claimed", "needs_design", "design_ready",
		"ready_for_implementation", "in_progress", "completed",
		"cancelled", "blocked",
	}

	// Oracle: the explicit transition map from processYAML.
	wantMap := map[string]map[string]bool{
		"todo":                     {"claimed": true, "needs_design": true, "blocked": true},
		"claimed":                  {"in_progress": true, "todo": true, "blocked": true},
		"in_progress":              {"completed": true, "blocked": true, "todo": true},
		"needs_design":             {"design_ready": true, "claimed": true},
		"design_ready":             {"ready_for_implementation": true, "needs_design": true},
		"ready_for_implementation": {"claimed": true, "todo": true},
		"blocked":                  {"todo": true},
		"completed":                {"todo": true},
		"cancelled":                {"todo": true},
	}

	// Add universal transitions from non-terminal states only.
	for _, s := range []string{"todo", "claimed", "needs_design", "design_ready", "ready_for_implementation", "in_progress", "blocked"} {
		if wantMap[s] == nil {
			wantMap[s] = make(map[string]bool)
		}
		wantMap[s]["cancelled"] = true
	}

	// Exhaustively check all 81 (from, to) pairs.
	checked := 0
	for _, from := range states {
		for _, to := range states {
			checked++

			var expected bool
			if from == to {
				expected = false
			} else {
				expected = wantMap[from][to]
			}

			got := sm.IsLegalTransition(from, to)
			if got != expected {
				t.Errorf("IsLegalTransition(%q, %q) = %v, want %v", from, to, got, expected)
			}
		}
	}

	if checked != 81 {
		t.Errorf("checked %d pairs, want 81", checked)
	}
}

// TestTransitionParity_UniversalCancelled specifically verifies that the
// universal_transitions: [cancelled] directive applies to every non-terminal
// state while leaving terminal states without implicit outbound edges.
func TestTransitionParity_UniversalCancelled(t *testing.T) {
	tmpDir := t.TempDir()
	weftDir := filepath.Join(tmpDir, ".weft")
	if err := os.MkdirAll(weftDir, 0o755); err != nil {
		t.Fatalf("create .weft dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(weftDir, "process.yaml"), []byte(processYAML), 0o644); err != nil {
		t.Fatalf("write process.yaml: %v", err)
	}

	def, err := Load(context.Background(), tmpDir, "")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	sm := NewStateMachine(def)

	nonTerminal := []string{
		"todo", "claimed", "needs_design", "design_ready",
		"ready_for_implementation", "in_progress", "blocked",
	}

	for _, from := range nonTerminal {
		if !sm.IsLegalTransition(from, "cancelled") {
			t.Errorf("IsLegalTransition(%q, %q) = false, want true (universal transition)", from, "cancelled")
		}
	}
	if sm.IsLegalTransition("completed", "cancelled") {
		t.Error("IsLegalTransition(\"completed\", \"cancelled\") = true, want false for terminal source")
	}

	// cancelled -> cancelled must be false (same-state).
	if sm.IsLegalTransition("cancelled", "cancelled") {
		t.Error("IsLegalTransition(\"cancelled\", \"cancelled\") = true, want false (same-state)")
	}
}
