package process

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// TestNoPluginFallback verifies that the Orchestrator works identically when
// no GateRouter is configured (nil) and when a GateRouter reports HasReviewProvider()=false.
// This simulates a build or configuration where the embedded plugin fails to
// load — all gate evaluations must fall back to direct invocation and the
// process state machine must function correctly.

// TestNoPluginFallback_NilRouter_GateEvaluation verifies that gate evaluation
// works via direct invocation when no GateRouter is configured at all.
func TestNoPluginFallback_NilRouter_GateEvaluation(t *testing.T) {
	orch := buildNoPluginOrchestrator(t)

	// All registered gates should be evaluable via direct invocation.
	for _, gateName := range []string{"structural", "static", "completeness", "design-coverage"} {
		t.Run(gateName, func(t *testing.T) {
			cr, err := orch.RunGate(context.Background(), gateName, nil)
			if err != nil {
				t.Fatalf("RunGate(%q) with nil router: unexpected error: %v", gateName, err)
			}
			result := fromCoreResult(t, cr)
			if result.Source != gateName {
				t.Errorf("expected Source %q, got %q", gateName, result.Source)
			}
			if result.Disposition != "pending" {
				t.Errorf("expected Disposition %q (direct fallback), got %q", "pending", result.Disposition)
			}
		})
	}
}

// TestNoPluginFallback_NoProvider_GateEvaluation verifies that gate evaluation
// works via direct invocation when a GateRouter is configured but HasReviewProvider()=false.
func TestNoPluginFallback_NoProvider_GateEvaluation(t *testing.T) {
	router := &fakeGateRouter{hasProvider: false}
	orch := buildNoPluginOrchestrator(t, router)

	for _, gateName := range []string{"structural", "static", "completeness", "design-coverage"} {
		t.Run(gateName, func(t *testing.T) {
			cr, err := orch.RunGate(context.Background(), gateName, nil)
			if err != nil {
				t.Fatalf("RunGate(%q) with no-provider router: unexpected error: %v", gateName, err)
			}
			result := fromCoreResult(t, cr)
			if result.Source != gateName {
				t.Errorf("expected Source %q, got %q", gateName, result.Source)
			}
			if result.Disposition != "pending" {
				t.Errorf("expected Disposition %q (direct fallback), got %q", "pending", result.Disposition)
			}
		})
	}
}

// TestNoPluginFallback_NilAndNoProvider_Identical verifies that nil router
// and no-provider router produce identical results for all registered gates.
func TestNoPluginFallback_NilAndNoProvider_Identical(t *testing.T) {
	orchNil := buildNoPluginOrchestrator(t)

	orchNoProvider := buildNoPluginOrchestrator(t, &fakeGateRouter{hasProvider: false})

	for _, gateName := range []string{"structural", "static", "completeness", "design-coverage"} {
		t.Run(gateName, func(t *testing.T) {
			nilCR, nilErr := orchNil.RunGate(context.Background(), gateName, nil)
			noProvCR, noProvErr := orchNoProvider.RunGate(context.Background(), gateName, nil)

			if nilErr != nil || noProvErr != nil {
				t.Fatalf("unexpected errors: nil=%v, noProvider=%v", nilErr, noProvErr)
			}
			nilResult := fromCoreResult(t, nilCR)
			noProvResult := fromCoreResult(t, noProvCR)
			if nilResult.Source != noProvResult.Source {
				t.Errorf("Source mismatch: nil=%q, noProvider=%q", nilResult.Source, noProvResult.Source)
			}
			if nilResult.Disposition != noProvResult.Disposition {
				t.Errorf("Disposition mismatch: nil=%q, noProvider=%q", nilResult.Disposition, noProvResult.Disposition)
			}
			if nilResult.Summary != noProvResult.Summary {
				t.Errorf("Summary mismatch: nil=%q, noProvider=%q", nilResult.Summary, noProvResult.Summary)
			}
		})
	}
}

// TestNoPluginFallback_UnknownGateStillErrors verifies that RunGate returns an
// error for unregistered gates regardless of plugin state.
func TestNoPluginFallback_UnknownGateStillErrors(t *testing.T) {
	t.Run("nil_router", func(t *testing.T) {
		orch := buildNoPluginOrchestrator(t)
		_, err := orch.RunGate(context.Background(), "nonexistent", nil)
		if err == nil {
			t.Fatal("expected error for unknown gate with nil router")
		}
		if !strings.Contains(err.Error(), "unknown gate") {
			t.Errorf("expected 'unknown gate' in error, got %q", err.Error())
		}
	})

	t.Run("no_provider_router", func(t *testing.T) {
		orch := buildNoPluginOrchestrator(t, &fakeGateRouter{hasProvider: false})
		_, err := orch.RunGate(context.Background(), "nonexistent", nil)
		if err == nil {
			t.Fatal("expected error for unknown gate with no-provider router")
		}
		if !strings.Contains(err.Error(), "unknown gate") {
			t.Errorf("expected 'unknown gate' in error, got %q", err.Error())
		}
	})
}

// TestNoPluginFallback_StateMachineTransitions verifies the full state machine
// works correctly without any plugin, exercising valid edges, invalid edges,
// auto-gated transitions, and advisory gates.
func TestNoPluginFallback_StateMachineTransitions(t *testing.T) {
	orch := buildNoPluginOrchestrator(t)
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
			name:       "claimed to in_progress is allowed (empty statusLog, precondition passes)",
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
			name:       "verified to reviewing is allowed (no gate)",
			fromStatus: "verified",
			toStatus:   "reviewing",
			wantAllow:  true,
		},
		{
			name:       "reviewing to completed is allowed without auto review_clean",
			fromStatus: "reviewing",
			toStatus:   "completed",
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
		{
			name:       "todo to cancelled via universal transition",
			fromStatus: "todo",
			toStatus:   "cancelled",
			wantAllow:  true,
		},
		{
			name:       "in_progress to cancelled via universal transition",
			fromStatus: "in_progress",
			toStatus:   "cancelled",
			wantAllow:  true,
		},
		{
			name:       "completed to todo is allowed (reopen)",
			fromStatus: "completed",
			toStatus:   "todo",
			wantAllow:  true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			task := &testTask{ID: "fallback-task", Status: tc.fromStatus}
			decision, err := orch.RequestTransition(ctx, task, tc.toStatus)
			if err != nil {
				t.Fatalf("RequestTransition: %v", err)
			}
			if decision.Allow != tc.wantAllow {
				t.Errorf("Allow = %v, want %v (reason: %s)", decision.Allow, tc.wantAllow, decision.Reason)
			}
			if tc.wantReason != "" && !strings.Contains(decision.Reason, tc.wantReason) {
				t.Errorf("reason %q does not contain %q", decision.Reason, tc.wantReason)
			}
		})
	}
}

// TestNoPluginFallback_PreconditionsWork verifies that preconditions evaluate
// correctly without any plugin loaded.
func TestNoPluginFallback_PreconditionsWork(t *testing.T) {
	def, err := ParseProcessYAML(softwareEngineeringProcessYAML())
	if err != nil {
		t.Fatalf("ParseProcessYAML(SE): %v", err)
	}

	sm := NewStateMachine(def)
	gates := newPopulatedRegistry()
	ctx := context.Background()

	// buildOrch constructs a fresh Orchestrator with a precondition registry
	// whose closures capture the supplied stores. Plugins capture their
	// dependencies at registration time, so each subtest needs its
	// own registry to vary store behaviour.
	buildOrch := func(t *testing.T, stores testStores) *Orchestrator {
		t.Helper()
		preconditions := NewPreconditionRegistry()
		if err := registerSDLCPreconditions(preconditions, stores); err != nil {
			t.Fatalf("registerSDLCPreconditions: %v", err)
		}
		return NewOrchestrator(def, sm, preconditions, gates, nil)
	}

	t.Run("precondition_blocks_without_approved_design", func(t *testing.T) {
		orch := buildOrch(t, testStores{
			StatusLogStore:    &fakeStatusLogStore{enteredDesign: true},
			ReviewResultStore: &fakeReviewResultStore{hasApproved: false},
		})
		// No GateRouter set — nil.

		task := &testTask{ID: "no-plugin-precond-1", Status: "claimed"}
		decision, err := orch.RequestTransition(ctx, task, "in_progress")
		if err != nil {
			t.Fatalf("RequestTransition: %v", err)
		}
		if decision.Allow {
			t.Error("expected Allow=false when design entered but not approved")
		}
		if !strings.Contains(decision.Reason, "approved design") {
			t.Errorf("expected reason about 'approved design', got %q", decision.Reason)
		}
	})

	t.Run("precondition_passes_with_approved_design", func(t *testing.T) {
		orch := buildOrch(t, testStores{
			StatusLogStore:    &fakeStatusLogStore{enteredDesign: true},
			ReviewResultStore: &fakeReviewResultStore{hasApproved: true},
		})

		task := &testTask{ID: "no-plugin-precond-2", Status: "claimed"}
		decision, err := orch.RequestTransition(ctx, task, "in_progress")
		if err != nil {
			t.Fatalf("RequestTransition: %v", err)
		}
		if !decision.Allow {
			t.Errorf("expected Allow=true when design is approved, got false: %s", decision.Reason)
		}
	})

	t.Run("precondition_passes_when_design_never_entered", func(t *testing.T) {
		orch := buildOrch(t, testStores{
			StatusLogStore: &fakeStatusLogStore{enteredDesign: false},
		})

		task := &testTask{ID: "no-plugin-precond-3", Status: "claimed"}
		decision, err := orch.RequestTransition(ctx, task, "in_progress")
		if err != nil {
			t.Fatalf("RequestTransition: %v", err)
		}
		if !decision.Allow {
			t.Errorf("expected Allow=true when task never entered design, got false: %s", decision.Reason)
		}
	})
}

// TestNoPluginFallback_HintsAndParams verifies that hints resolve and
// operational parameters are accessible without any plugin loaded.
func TestNoPluginFallback_HintsAndParams(t *testing.T) {
	def, err := ParseProcessYAML(softwareEngineeringProcessYAML())
	if err != nil {
		t.Fatalf("ParseProcessYAML(SE): %v", err)
	}

	sm := NewStateMachine(def)
	preconditions := NewPreconditionRegistry()
	if err := registerSDLCPreconditions(preconditions, testStores{}); err != nil {
		t.Fatalf("registerSDLCPreconditions: %v", err)
	}
	gates := newPopulatedRegistry()
	hints := NewHintResolver(def.Hints)
	orch := NewOrchestrator(def, sm, preconditions, gates, hints)
	// No GateRouter set.

	t.Run("hint_resolves", func(t *testing.T) {
		result := orch.ResolveHint("transition.completed", map[string]string{"task_id": "T-99"})
		if result == "" {
			t.Error("expected non-empty hint for transition.completed")
		}
		if !strings.Contains(result, "completed") {
			t.Errorf("expected hint to contain 'completed', got %q", result)
		}
	})

	t.Run("params_accessible", func(t *testing.T) {
		params := orch.Params()
		if params.ClaimTimeout != 30*time.Minute {
			t.Errorf("expected ClaimTimeout 30m, got %v", params.ClaimTimeout)
		}
		if params.MaxAttempts != 3 {
			t.Errorf("expected MaxAttempts 3, got %d", params.MaxAttempts)
		}
	})
}

// TestNoPluginFallback_ClearRouterReverts verifies that reconstructing without
// a GateRouter after previously having a provider reverts to direct invocation,
// simulating a plugin unload at runtime.
func TestNoPluginFallback_ClearRouterReverts(t *testing.T) {
	orchWithProvider := buildNoPluginOrchestrator(t, &fakeGateRouter{hasProvider: true, review: nil, err: context.Canceled})
	if _, err := orchWithProvider.RunGate(context.Background(), "structural", nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("provider-backed RunGate error = %v, want context.Canceled", err)
	}

	orch := buildNoPluginOrchestrator(t)
	cr, err := orch.RunGate(context.Background(), "structural", nil)
	if err != nil {
		t.Fatalf("RunGate after reconstructing without router: unexpected error: %v", err)
	}
	result := fromCoreResult(t, cr)
	if result.Disposition != "pending" {
		t.Errorf("expected Disposition %q (direct fallback), got %q", "pending", result.Disposition)
	}
}

// buildNoPluginOrchestrator creates an Orchestrator from the embedded
// software-engineering process definition WITHOUT any GateRouter set,
// simulating a no-plugin configuration.
//
// A minimal empty mockStatusLogStore is wired so the
// approved_design_if_required precondition (which is fail-CLOSED on a
// nil statusLog) doesn't block the
// no-design-path happy path. The "no plugin" scenario this helper models is
// "no GateRouter, no review provider", not "no host stores".
func buildNoPluginOrchestrator(t *testing.T, routers ...GateRouter) *Orchestrator {
	t.Helper()

	def, err := ParseProcessYAML(softwareEngineeringProcessYAML())
	if err != nil {
		t.Fatalf("ParseProcessYAML(SE): %v", err)
	}

	sm := NewStateMachine(def)
	preconditions := NewPreconditionRegistry()
	if err := registerSDLCPreconditions(preconditions, testStores{
		StatusLogStore: &mockStatusLogStore{},
	}); err != nil {
		t.Fatalf("registerSDLCPreconditions: %v", err)
	}
	gates := newPopulatedRegistry()

	var router GateRouter
	if len(routers) > 0 {
		router = routers[0]
	}

	orch, err := NewOrchestratorFromDeps(OrchestratorDeps{
		Def:           def,
		SM:            sm,
		Preconditions: preconditions,
		Gates:         gates,
		GateRouter:    router,
	})
	if err != nil {
		t.Fatalf("NewOrchestratorFromDeps: %v", err)
	}
	return orch
}
