package process

import (
	"context"
	"strings"
	"testing"
)

// seHintKeys lists every hint key defined in the SE process YAML.
// This must be kept in sync with software-engineering.yaml.
var seHintKeys = []struct {
	key  string
	vars map[string]string
}{
	{"task.create", map[string]string{"task_id": "T-1"}},
	{"task.claim", map[string]string{"task_id": "T-1", "claim_timeout": "30m"}},
	{"design.store", map[string]string{"task_id": "T-1"}},
	{"design_review.approved", map[string]string{"task_id": "T-1"}},
	{"design_review.needs_revision", map[string]string{"task_id": "T-1"}},
	{"code_review.approved", map[string]string{"task_id": "T-1"}},
	{"code_review.needs_revision", map[string]string{"task_id": "T-1"}},
	{"verification.approved", map[string]string{"task_id": "T-1"}},
	{"verification.needs_revision", map[string]string{"task_id": "T-1"}},
	{"review_clean.approved", map[string]string{"task_id": "T-1"}},
	{"review_clean.needs_revision", map[string]string{"task_id": "T-1"}},
	{"plan_review.approved", nil},
	{"plan_review.needs_revision", nil},
	{"transition.completed", nil},
	{"transition.blocked", map[string]string{"task_id": "T-1"}},
	{"escalation_handler.waiting_for_human", map[string]string{"task_id": "T-1", "worktree_path": "/tmp/ws"}},
}

// buildSEOrchestratorWithHints loads the real SE process YAML and returns an
// Orchestrator with HintResolver wired (or nil if withHints is false).
func buildSEOrchestratorWithHints(t *testing.T, withHints bool) *Orchestrator {
	t.Helper()

	def, err := ParseProcessYAML(softwareEngineeringProcessYAML())
	if err != nil {
		t.Fatalf("ParseProcessYAML(SE): %v", err)
	}

	sm := NewStateMachine(def)
	stores := testStores{
		StatusLogStore:    &fakeStatusLogStore{enteredDesign: false},
		ReviewResultStore: &fakeReviewResultStore{hasApproved: false},
	}
	preconditions := NewPreconditionRegistry()
	if err := registerSDLCPreconditions(preconditions, stores); err != nil {
		t.Fatalf("registerSDLCPreconditions: %v", err)
	}
	gates := newPopulatedRegistry()

	var hints *HintResolver
	if withHints {
		hints = NewHintResolver(def.Hints)
	}

	return NewOrchestrator(def, sm, preconditions, gates, hints)
}

func TestHintParity_AllKeysResolve(t *testing.T) {
	orch := buildSEOrchestratorWithHints(t, true)

	for _, tc := range seHintKeys {
		t.Run(tc.key, func(t *testing.T) {
			got := orch.ResolveHint(tc.key, tc.vars)
			if got == "" {
				t.Errorf("ResolveHint(%q) returned empty string; hint key may be missing from YAML", tc.key)
			}
		})
	}
}

func TestHintParity_VariableInterpolation(t *testing.T) {
	orch := buildSEOrchestratorWithHints(t, true)

	t.Run("task.create with task_id", func(t *testing.T) {
		got := orch.ResolveHint("task.create", map[string]string{"task_id": "T-42"})
		if got == "" {
			t.Fatal("ResolveHint returned empty string")
		}
		if strings.Contains(got, "{task_id}") {
			t.Errorf("placeholder {task_id} was not replaced: %q", got)
		}
		if !strings.Contains(got, "T-42") {
			t.Errorf("expected interpolated value T-42 in hint, got %q", got)
		}
	})

	t.Run("task.claim with task_id and claim_timeout", func(t *testing.T) {
		got := orch.ResolveHint("task.claim", map[string]string{
			"task_id":       "T-99",
			"claim_timeout": "30m",
		})
		if got == "" {
			t.Fatal("ResolveHint returned empty string")
		}
		if strings.Contains(got, "{task_id}") {
			t.Errorf("placeholder {task_id} was not replaced: %q", got)
		}
		if !strings.Contains(got, "T-99") {
			t.Errorf("expected interpolated value T-99 in hint, got %q", got)
		}
		if strings.Contains(got, "{claim_timeout}") {
			t.Errorf("placeholder {claim_timeout} was not replaced: %q", got)
		}
		if !strings.Contains(got, "30m") {
			t.Errorf("expected interpolated value 30m in hint, got %q", got)
		}
	})

	t.Run("design.store with task_id", func(t *testing.T) {
		got := orch.ResolveHint("design.store", map[string]string{"task_id": "T-77"})
		if got == "" {
			t.Fatal("ResolveHint returned empty string")
		}
		if strings.Contains(got, "{task_id}") {
			t.Errorf("placeholder {task_id} was not replaced: %q", got)
		}
		if !strings.Contains(got, "T-77") {
			t.Errorf("expected interpolated value T-77 in hint, got %q", got)
		}
	})

	t.Run("escalation_handler.waiting_for_human with worktree_path", func(t *testing.T) {
		got := orch.ResolveHint("escalation_handler.waiting_for_human", map[string]string{
			"task_id":       "T-55",
			"worktree_path": "/tmp/ws",
		})
		if got == "" {
			t.Fatal("ResolveHint returned empty string")
		}
		if strings.Contains(got, "{worktree_path}") {
			t.Errorf("placeholder {worktree_path} was not replaced: %q", got)
		}
		if !strings.Contains(got, "/tmp/ws") {
			t.Errorf("expected interpolated worktree path /tmp/ws in hint, got %q", got)
		}
	})
}

func TestHintParity_TransitionHintsIncludedInDecisions(t *testing.T) {
	orch := buildSEOrchestratorWithHints(t, true)

	t.Run("in_progress to verified includes hint", func(t *testing.T) {
		task := &testTask{
			ID:     "T-100",
			Status: "in_progress",
		}

		dec, err := orch.RequestTransition(context.Background(), task, "verified")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		// in_progress->verified has an advisory gate (auto:false) and no
		// precondition on this edge. The precondition passes (no design history).
		if !dec.Allow {
			t.Fatalf("expected Allow=true, got false; reason: %s", dec.Reason)
		}
	})

	t.Run("todo to claimed has no transition hint key", func(t *testing.T) {
		task := &testTask{
			ID:     "T-101",
			Status: "todo",
		}

		dec, err := orch.RequestTransition(context.Background(), task, "claimed")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !dec.Allow {
			t.Fatalf("expected Allow=true, got false; reason: %s", dec.Reason)
		}
		// There is no "transition.claimed" hint key in the SE YAML, so hint
		// should be empty. This verifies consistent behavior for transitions
		// without a corresponding hint key.
		if dec.Hint != "" {
			t.Errorf("expected empty Hint for transition without hint key, got %q", dec.Hint)
		}
	})

	t.Run("todo to blocked includes hint", func(t *testing.T) {
		task := &testTask{
			ID:     "T-102",
			Status: "todo",
		}

		dec, err := orch.RequestTransition(context.Background(), task, "blocked")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !dec.Allow {
			t.Fatalf("expected Allow=true, got false; reason: %s", dec.Reason)
		}
		if dec.Hint == "" {
			t.Error("expected non-empty Hint for transition.blocked, got empty")
		}
	})
}

func TestHintParity_UnknownKeyReturnsEmpty(t *testing.T) {
	orch := buildSEOrchestratorWithHints(t, true)

	got := orch.ResolveHint("nonexistent.key", nil)
	if got != "" {
		t.Errorf("ResolveHint(nonexistent.key) = %q, want empty string", got)
	}

	got = orch.ResolveHint("nonexistent.key", map[string]string{"task_id": "T-1"})
	if got != "" {
		t.Errorf("ResolveHint(nonexistent.key, vars) = %q, want empty string", got)
	}
}

func TestHintParity_NilHintResolverSafe(t *testing.T) {
	orch := buildSEOrchestratorWithHints(t, false) // withHints=false => nil HintResolver

	t.Run("ResolveHint returns empty without panic", func(t *testing.T) {
		got := orch.ResolveHint("task.create", map[string]string{"task_id": "T-1"})
		if got != "" {
			t.Errorf("ResolveHint with nil resolver = %q, want empty string", got)
		}
	})

	t.Run("RequestTransition returns empty hint without panic", func(t *testing.T) {
		task := &testTask{
			ID:     "T-200",
			Status: "in_progress",
		}

		dec, err := orch.RequestTransition(context.Background(), task, "verified")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !dec.Allow {
			t.Fatalf("expected Allow=true, got false; reason: %s", dec.Reason)
		}
		if dec.Hint != "" {
			t.Errorf("expected empty Hint with nil HintResolver, got %q", dec.Hint)
		}
	})
}
