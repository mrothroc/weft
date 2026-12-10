package process

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Mock stores are defined in preconditions_test.go (same package).

// --- E2E Tests ---

// TestE2E_DefaultProcessLoadsFromEmbedded verifies that Load with no config and
// no custom file falls back to the embedded "default" process, which has 4
// states and basic transitions.
func TestE2E_DefaultProcessLoadsFromEmbedded(t *testing.T) {
	// Use a temp dir with no .weft/process.yaml — forces fallback to embedded default.
	tmpDir := t.TempDir()

	def, err := Load(context.Background(), tmpDir, "")
	if err != nil {
		t.Fatalf("Load default: %v", err)
	}

	if def.Name != "default" {
		t.Errorf("expected process name %q, got %q", "default", def.Name)
	}
	if len(def.States) != 4 {
		t.Errorf("expected 4 states, got %d", len(def.States))
	}

	// Verify the expected states exist.
	for _, name := range []string{"todo", "in_progress", "completed", "cancelled"} {
		if _, ok := def.States[name]; !ok {
			t.Errorf("missing expected state %q", name)
		}
	}

	// Create a StateMachine and verify basic transitions.
	sm := NewStateMachine(def)

	tests := []struct {
		from, to string
		want     bool
	}{
		{"todo", "in_progress", true},
		{"in_progress", "completed", true},
		{"in_progress", "todo", true},
		{"completed", "todo", true},
		{"todo", "cancelled", true},         // universal
		{"in_progress", "cancelled", true},  // universal
		{"todo", "completed", false},        // no direct edge
		{"completed", "in_progress", false}, // no edge
		{"cancelled", "cancelled", false},   // same-state
	}
	for _, tc := range tests {
		got := sm.IsLegalTransition(tc.from, tc.to)
		if got != tc.want {
			t.Errorf("IsLegalTransition(%q, %q) = %v, want %v", tc.from, tc.to, got, tc.want)
		}
	}
}

// TestE2E_ConfigProcessLoadsNamedProcess verifies that Load with
// "software-engineering" config name loads the SE process with 13 states,
// gate bindings, and preconditions. It creates a full Orchestrator and
// verifies transition decisions including auto-gated and advisory gates.
func TestE2E_ConfigProcessLoadsNamedProcess(t *testing.T) {
	tmpDir := t.TempDir() // No .weft/process.yaml — tier 2 kicks in.
	provider := NewProcessProviderFromMap(map[string][]byte{
		"software-engineering": softwareEngineeringProcessYAML(),
	})

	def, err := LoadWithProvider(context.Background(), tmpDir, "software-engineering", provider)
	if err != nil {
		t.Fatalf("Load SE process: %v", err)
	}

	if def.Name != "software-engineering" {
		t.Errorf("expected process name %q, got %q", "software-engineering", def.Name)
	}
	if len(def.States) != 13 {
		t.Errorf("expected 13 states, got %d", len(def.States))
	}

	// Build the full Orchestrator. This test was originally wired with empty
	// stores (`testStores{}`), which silently exercised the fails-OPEN bug in
	// approved_design_if_required. An earlier change updated that precondition to
	// fail-CLOSED when statusLog is nil, so the
	// happy-path "task never entered design" expectation now needs a real
	// (empty) statusLog implementation. The TestApprovedDesignIfRequired_NilStatusLogStore
	// regression test asserts the fail-closed behavior directly.
	sm := NewStateMachine(def)
	preconditions := NewPreconditionRegistry()
	if err := registerSDLCPreconditions(preconditions, testStores{
		StatusLogStore: &mockStatusLogStore{},
	}); err != nil {
		t.Fatalf("registerSDLCPreconditions: %v", err)
	}
	gates := newPopulatedRegistry()
	hints := NewHintResolver(def.Hints)

	orch := NewOrchestrator(def, sm, preconditions, gates, hints)
	ctx := context.Background()

	tests := []struct {
		name       string
		fromStatus string
		toStatus   string
		wantAllow  bool
		wantReason string // substring match
	}{
		{
			name:       "todo to claimed is allowed",
			fromStatus: "todo",
			toStatus:   "claimed",
			wantAllow:  true,
		},
		{
			name:       "claimed to in_progress is allowed (no design path, empty statusLog)",
			fromStatus: "claimed",
			toStatus:   "in_progress",
			wantAllow:  true,
		},
		{
			name:       "in_progress to verified is allowed (advisory gate)",
			fromStatus: "in_progress",
			toStatus:   "verified",
			wantAllow:  true,
		},
		{
			name:       "design_ready to ready_for_implementation is auto-gated",
			fromStatus: "design_ready",
			toStatus:   "ready_for_implementation",
			wantAllow:  false,
			wantReason: "auto-gated",
		},
		{
			name:       "todo to completed is invalid edge",
			fromStatus: "todo",
			toStatus:   "completed",
			wantAllow:  false,
			wantReason: "not allowed by the process definition",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			task := &testTask{
				ID:     "test-task-1",
				Status: tc.fromStatus,
			}
			decision, err := orch.RequestTransition(ctx, task, tc.toStatus)
			if err != nil {
				t.Fatalf("RequestTransition: %v", err)
			}
			if decision.Allow != tc.wantAllow {
				t.Errorf("Allow = %v, want %v (reason: %s)", decision.Allow, tc.wantAllow, decision.Reason)
			}
			if tc.wantReason != "" && decision.Reason == "" {
				t.Errorf("expected reason containing %q, got empty", tc.wantReason)
			}
			if tc.wantReason != "" && decision.Reason != "" {
				if !strings.Contains(decision.Reason, tc.wantReason) {
					t.Errorf("reason %q does not contain %q", decision.Reason, tc.wantReason)
				}
			}
		})
	}
}

// TestE2E_CustomProcessFileOverridesConfig verifies that a custom
// .weft/process.yaml takes precedence over a named config process.
func TestE2E_CustomProcessFileOverridesConfig(t *testing.T) {
	tmpDir := t.TempDir()
	weftDir := filepath.Join(tmpDir, ".weft")
	if err := os.MkdirAll(weftDir, 0o755); err != nil {
		t.Fatalf("create .weft dir: %v", err)
	}

	customYAML := `process:
  name: my-custom-process
  version: "1.0"
  description: "Custom override"
states:
  - name: open
  - name: closed
    terminal: true
    terminal_kind: success
initial: open
transitions:
  - from: open
    to: [closed]
  - from: closed
    to: [open]
universal_transitions: []
gate_bindings: []
preconditions: []
gates: {}
hints: {}
params:
  claim_timeout: 15m
  max_attempts: 1
  poison_task_escalation: false
`
	if err := os.WriteFile(filepath.Join(weftDir, "process.yaml"), []byte(customYAML), 0o644); err != nil {
		t.Fatalf("write process.yaml: %v", err)
	}

	// Even though we request "software-engineering", the custom file wins.
	provider := NewProcessProviderFromMap(map[string][]byte{
		"software-engineering": softwareEngineeringProcessYAML(),
	})
	def, err := LoadWithProvider(context.Background(), tmpDir, "software-engineering", provider)
	if err != nil {
		t.Fatalf("Load with custom file: %v", err)
	}

	if def.Name != "my-custom-process" {
		t.Errorf("expected process name %q (custom), got %q", "my-custom-process", def.Name)
	}
	if len(def.States) != 2 {
		t.Errorf("expected 2 states, got %d", len(def.States))
	}
	if def.Params.ClaimTimeout != 15*time.Minute {
		t.Errorf("expected claim_timeout 15m, got %v", def.Params.ClaimTimeout)
	}

	// Verify transitions work for the custom process.
	sm := NewStateMachine(def)
	if !sm.IsLegalTransition("open", "closed") {
		t.Error("open→closed should be valid")
	}
	if !sm.IsLegalTransition("closed", "open") {
		t.Error("closed→open should be valid")
	}
	if sm.IsLegalTransition("open", "open") {
		t.Error("open→open (same-state) should be invalid")
	}
}

// TestE2E_FullOrchestratorPipeline tests the full Orchestrator pipeline with
// real PreconditionRegistry and mock stores, exercising precondition checks,
// gate bindings, and hint resolution end-to-end.
func TestE2E_FullOrchestratorPipeline(t *testing.T) {
	// Load the SE process from embedded YAML.
	def, err := ParseProcessYAML(softwareEngineeringProcessYAML())
	if err != nil {
		t.Fatalf("ParseProcessYAML: %v", err)
	}

	sm := NewStateMachine(def)
	gates := newPopulatedRegistry()
	hints := NewHintResolver(def.Hints)

	// Mock stores: task never entered needs_design, so precondition passes.
	statusLog := &mockStatusLogStore{transitions: []testStatusTransition{
		{TaskID: "task-1", FromStatus: "todo", ToStatus: "claimed"},
	}}
	reviewResults := &mockReviewResultStore{results: nil}

	stores := testStores{
		StatusLogStore:    statusLog,
		ReviewResultStore: reviewResults,
	}

	preconditions := NewPreconditionRegistry()
	if err := registerSDLCPreconditions(preconditions, stores); err != nil {
		t.Fatalf("registerSDLCPreconditions: %v", err)
	}

	orch := NewOrchestrator(def, sm, preconditions, gates, hints)
	ctx := context.Background()

	// (a) todo → claimed: allowed, hint resolved.
	t.Run("todo_to_claimed", func(t *testing.T) {
		task := &testTask{ID: "task-1", Status: "todo"}
		decision, err := orch.RequestTransition(ctx, task, "claimed")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !decision.Allow {
			t.Fatalf("expected Allow=true, got false: %s", decision.Reason)
		}
		// The SE process does not define transition.claimed hint, so hint may be empty.
		// That's fine — the hint resolver is still exercised.
	})

	// (b) claimed → in_progress: allowed (task never entered needs_design).
	t.Run("claimed_to_in_progress_no_design_path", func(t *testing.T) {
		task := &testTask{ID: "task-1", Status: "claimed"}
		decision, err := orch.RequestTransition(ctx, task, "in_progress")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !decision.Allow {
			t.Fatalf("expected Allow=true (no design path), got false: %s", decision.Reason)
		}
	})

	// (c) design_ready → ready_for_implementation: blocked (auto-gated).
	t.Run("design_ready_to_rfi_auto_gated", func(t *testing.T) {
		task := &testTask{ID: "task-2", Status: "design_ready"}
		decision, err := orch.RequestTransition(ctx, task, "ready_for_implementation")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if decision.Allow {
			t.Fatal("expected Allow=false (auto-gated), got true")
		}
		if !strings.Contains(decision.Reason, "auto-gated") {
			t.Errorf("expected reason to mention 'auto-gated', got: %s", decision.Reason)
		}
	})

	// (d) in_progress → verified: allowed (advisory gate), hint includes "Verification".
	t.Run("in_progress_to_verified_advisory", func(t *testing.T) {
		task := &testTask{ID: "task-1", Status: "in_progress"}
		decision, err := orch.RequestTransition(ctx, task, "verified")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !decision.Allow {
			t.Fatalf("expected Allow=true (advisory gate), got false: %s", decision.Reason)
		}
	})

	// (e) claimed → in_progress with design path: blocked by precondition.
	t.Run("claimed_to_in_progress_design_path_no_approval", func(t *testing.T) {
		// This task entered needs_design but has no approved design review.
		designStatusLog := &mockStatusLogStore{transitions: []testStatusTransition{
			{TaskID: "task-3", FromStatus: "todo", ToStatus: "needs_design"},
			{TaskID: "task-3", FromStatus: "needs_design", ToStatus: "design_ready"},
			{TaskID: "task-3", FromStatus: "design_ready", ToStatus: "claimed"},
		}}
		designStores := testStores{
			StatusLogStore:    designStatusLog,
			ReviewResultStore: &mockReviewResultStore{results: nil}, // No approved review.
		}
		designPreconditions := NewPreconditionRegistry()
		if err := registerSDLCPreconditions(designPreconditions, designStores); err != nil {
			t.Fatalf("registerSDLCPreconditions: %v", err)
		}
		designOrch := NewOrchestrator(def, sm, designPreconditions, gates, hints)

		task := &testTask{ID: "task-3", Status: "claimed"}
		decision, err := designOrch.RequestTransition(ctx, task, "in_progress")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if decision.Allow {
			t.Fatal("expected Allow=false (design path, no approval), got true")
		}
		if !strings.Contains(decision.Reason, "approved design") {
			t.Errorf("expected reason to mention 'approved design', got: %s", decision.Reason)
		}
	})

	// (f) claimed → in_progress with design path AND approved review: allowed.
	t.Run("claimed_to_in_progress_design_path_with_approval", func(t *testing.T) {
		approvedStatusLog := &mockStatusLogStore{transitions: []testStatusTransition{
			{TaskID: "task-4", FromStatus: "todo", ToStatus: "needs_design"},
		}}
		approvedReviews := &mockReviewResultStore{results: []testReviewRecord{
			{TaskID: "task-4", ReviewType: "design", Verdict: "approved"},
		}}
		approvedStores := testStores{
			StatusLogStore:    approvedStatusLog,
			ReviewResultStore: approvedReviews,
		}
		approvedPreconditions := NewPreconditionRegistry()
		if err := registerSDLCPreconditions(approvedPreconditions, approvedStores); err != nil {
			t.Fatalf("registerSDLCPreconditions: %v", err)
		}
		approvedOrch := NewOrchestrator(def, sm, approvedPreconditions, gates, hints)

		task := &testTask{ID: "task-4", Status: "claimed"}
		decision, err := approvedOrch.RequestTransition(ctx, task, "in_progress")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !decision.Allow {
			t.Fatalf("expected Allow=true (design approved), got false: %s", decision.Reason)
		}
	})
}

// TestE2E_HintResolverIntegration verifies that the HintResolver correctly
// resolves hints from the SE process definition and that Params returns
// the expected operational parameters.
func TestE2E_HintResolverIntegration(t *testing.T) {
	def, err := ParseProcessYAML(softwareEngineeringProcessYAML())
	if err != nil {
		t.Fatalf("ParseProcessYAML: %v", err)
	}

	sm := NewStateMachine(def)
	preconditions := NewPreconditionRegistry()
	if err := registerSDLCPreconditions(preconditions, testStores{}); err != nil {
		t.Fatalf("registerSDLCPreconditions: %v", err)
	}
	gates := newPopulatedRegistry()
	hints := NewHintResolver(def.Hints)

	orch := NewOrchestrator(def, sm, preconditions, gates, hints)

	// Verify key action hints resolve to non-empty strings.
	hintKeys := []struct {
		key           string
		wantSubstring string
	}{
		{"task.create", "claim"},
		{"task.claim", "progress"},
		{"design.store", "review"},
		{"design_review.approved", "ready_for_implementation"},
		{"design_review.needs_revision", "revision"},
		{"code_review.approved", "Verification"},
		{"code_review.needs_revision", "findings"},
		{"transition.completed", "completed"},
		{"transition.blocked", "blocked"},
	}

	vars := map[string]string{"task_id": "T-42", "claim_timeout": "30m"}

	for _, tc := range hintKeys {
		t.Run(tc.key, func(t *testing.T) {
			result := orch.ResolveHint(tc.key, vars)
			if result == "" {
				t.Errorf("ResolveHint(%q) returned empty string", tc.key)
			}
			if tc.wantSubstring != "" && !strings.Contains(result, tc.wantSubstring) {
				t.Errorf("ResolveHint(%q) = %q, want substring %q", tc.key, result, tc.wantSubstring)
			}
		})
	}

	// Verify variable interpolation.
	t.Run("variable_interpolation", func(t *testing.T) {
		result := orch.ResolveHint("task.create", vars)
		if !strings.Contains(result, "T-42") {
			t.Errorf("expected task_id T-42 in hint, got: %q", result)
		}
	})

	// Verify unknown hint returns empty.
	t.Run("unknown_hint", func(t *testing.T) {
		result := orch.ResolveHint("nonexistent.key", vars)
		if result != "" {
			t.Errorf("expected empty for unknown hint, got: %q", result)
		}
	})

	// Verify Params returns correct claim_timeout.
	t.Run("params_claim_timeout", func(t *testing.T) {
		params := orch.Params()
		if params.ClaimTimeout != 30*time.Minute {
			t.Errorf("expected ClaimTimeout 30m, got %v", params.ClaimTimeout)
		}
	})

	// Verify Params returns correct max_attempts.
	t.Run("params_max_attempts", func(t *testing.T) {
		params := orch.Params()
		if params.MaxAttempts != 3 {
			t.Errorf("expected MaxAttempts 3, got %d", params.MaxAttempts)
		}
	})

	// Verify Params returns correct poison_task_escalation.
	t.Run("params_poison_task_escalation", func(t *testing.T) {
		params := orch.Params()
		if !params.PoisonTaskEscalation {
			t.Error("expected PoisonTaskEscalation true, got false")
		}
	})
}
