package process

import (
	"context"
	"encoding/json"
	"testing"
)

// TestCloudGateRouting verifies that cloud gate evaluation requests are routed
// through the GateRouter when a cloud provider is active. It tests all three
// cloud gate types (code-review, design-review, plan-review) and verifies the
// full gate protocol: task_context, process_state, gate_config → verdict + findings.
func TestCloudGateRouting(t *testing.T) {
	t.Run("cloud gates route through GateRouter", func(t *testing.T) {
		cloudFindings := []testFinding{
			{
				Severity:       "HIGH",
				Category:       "security",
				Message:        "SQL injection vulnerability detected",
				Recommendation: "Use parameterized queries",
				ActionClass:    "AUTO_FIX",
			},
			{
				Severity:       "MEDIUM",
				Category:       "style",
				Message:        "Function too long",
				Recommendation: "Extract helper functions",
				ActionClass:    "HUMAN_DECISION",
			},
		}
		router := &fakeGateRouter{
			hasProvider: true,
			review: &testGateResult{
				Source:      "cloud:code-review",
				Score:       72.5,
				Disposition: "NEEDS_REVISION",
				Findings:    cloudFindings,
				Summary:     "2 findings: 1 high, 1 medium",
			},
		}
		orch := buildOrchestratorWithGateRouter(t, router)

		// Register cloud gates.
		orch.gates.RegisterCloudGates("code-review", "design-review", "plan-review")

		// Build artifact with full gate protocol fields.
		artifact := map[string]any{
			"task_context": map[string]any{
				"task_id": "task-123",
				"status":  "in_progress",
			},
			"process_state": map[string]any{
				"current_phase": "implementation",
			},
			"gate_config": map[string]any{
				"threshold": 0.7,
			},
		}

		cr, err := orch.RunGate(context.Background(), "code-review", artifact)
		if err != nil {
			t.Fatalf("RunGate(code-review): %v", err)
		}

		result := fromCoreResult(t, cr)
		if result.Source != "cloud:code-review" {
			t.Errorf("Source = %q, want %q", result.Source, "cloud:code-review")
		}
		if result.Score != 72.5 {
			t.Errorf("Score = %f, want 72.5", result.Score)
		}
		if result.Disposition != "NEEDS_REVISION" {
			t.Errorf("Disposition = %q, want %q", result.Disposition, "NEEDS_REVISION")
		}
		if len(result.Findings) != 2 {
			t.Fatalf("expected 2 findings, got %d", len(result.Findings))
		}

		// Verify finding fields are correctly mapped.
		f := result.Findings[0]
		if f.Severity != "HIGH" {
			t.Errorf("Findings[0].Severity = %q, want %q", f.Severity, "HIGH")
		}
		if f.Category != "security" {
			t.Errorf("Findings[0].Category = %q, want %q", f.Category, "security")
		}
		if f.ActionClass != "AUTO_FIX" {
			t.Errorf("Findings[0].ActionClass = %q, want %q", f.ActionClass, "AUTO_FIX")
		}

		// Verify the request was routed with the correct gate name.
		if router.lastReq == nil {
			t.Fatal("expected router to receive a request")
		}
		if router.lastReq.GateName != "code-review" {
			t.Errorf("routed gate = %q, want %q", router.lastReq.GateName, "code-review")
		}
	})

	t.Run("all three cloud gate types route correctly", func(t *testing.T) {
		for _, gateName := range []string{"code-review", "design-review", "plan-review"} {
			t.Run(gateName, func(t *testing.T) {
				router := &fakeGateRouter{
					hasProvider: true,
					review: &testGateResult{
						Source:      "cloud:" + gateName,
						Score:       90.0,
						Disposition: "APPROVED",
						Summary:     "All checks passed",
					},
				}
				orch := buildOrchestratorWithGateRouter(t, router)
				orch.gates.RegisterCloudGates("code-review", "design-review", "plan-review")

				cr, err := orch.RunGate(context.Background(), gateName, nil)
				if err != nil {
					t.Fatalf("RunGate(%s): %v", gateName, err)
				}
				result := fromCoreResult(t, cr)
				if result.Source != "cloud:"+gateName {
					t.Errorf("Source = %q, want %q", result.Source, "cloud:"+gateName)
				}
				if router.lastReq.GateName != gateName {
					t.Errorf("routed gate = %q, want %q", router.lastReq.GateName, gateName)
				}
			})
		}
	})

	t.Run("cloud gate without provider returns error", func(t *testing.T) {
		orch := buildOrchestrator(t, false, testStores{})
		orch.gates.RegisterCloudGates("code-review")

		// No router set — cloud gate should fail, not silently fall back.
		_, err := orch.RunGate(context.Background(), "code-review", nil)
		if err == nil {
			t.Fatal("expected error when no cloud provider is available")
		}
		if got := err.Error(); got != `gate "code-review" requires an active review provider` {
			t.Errorf("error = %q, want the missing review provider", got)
		}
	})

	t.Run("cloud gate with inactive provider returns error", func(t *testing.T) {
		router := &fakeGateRouter{hasProvider: false}
		orch := buildOrchestratorWithGateRouter(t, router)
		orch.gates.RegisterCloudGates("design-review")

		_, err := orch.RunGate(context.Background(), "design-review", nil)
		if err == nil {
			t.Fatal("expected error when provider is inactive")
		}
	})

	t.Run("RouteGate delegates to GateRouter", func(t *testing.T) {
		router := &fakeGateRouter{
			hasProvider: true,
			review: &testGateResult{
				Source:      "cloud:plan-review",
				Score:       85.0,
				Disposition: "APPROVED",
			},
		}
		orch := buildOrchestratorWithGateRouter(t, router)
		orch.gates.RegisterCloudGates("plan-review")

		cr, err := orch.RouteGate(context.Background(), "plan-review", nil)
		if err != nil {
			t.Fatalf("RouteGate: %v", err)
		}
		result := fromCoreResult(t, cr)
		if result.Disposition != "APPROVED" {
			t.Errorf("Disposition = %q, want %q", result.Disposition, "APPROVED")
		}
	})

	t.Run("deterministic gate still falls back when no provider", func(t *testing.T) {
		orch := buildOrchestrator(t, false, testStores{})

		// "structural" is a deterministic gate, not a cloud gate.
		cr, err := orch.RunGate(context.Background(), "structural", nil)
		if err != nil {
			t.Fatalf("RunGate(structural): %v", err)
		}
		result := fromCoreResult(t, cr)
		// Falls back to direct invocation (returns "pending" placeholder).
		if result.Disposition != "pending" {
			t.Errorf("Disposition = %q, want %q", result.Disposition, "pending")
		}
	})
}

// TestCloudGateFallback verifies that when no cloud plugin provides gate
// evaluation, the orchestrator falls back to local deterministic gates for
// non-cloud gates and returns an error for cloud-only gates.
func TestCloudGateFallback(t *testing.T) {
	t.Run("deterministic gate falls back to direct invocation with nil router", func(t *testing.T) {
		orch := buildOrchestrator(t, false, testStores{})

		cr, err := orch.RunGate(context.Background(), "structural", nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		result := fromCoreResult(t, cr)
		if result.Source != "structural" {
			t.Errorf("Source = %q, want %q", result.Source, "structural")
		}
		if result.Disposition != "pending" {
			t.Errorf("Disposition = %q, want %q", result.Disposition, "pending")
		}
	})

	t.Run("deterministic gate falls back when router has no provider", func(t *testing.T) {
		orch := buildOrchestratorWithGateRouter(t, &fakeGateRouter{hasProvider: false})

		cr, err := orch.RunGate(context.Background(), "structural", nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		result := fromCoreResult(t, cr)
		if result.Disposition != "pending" {
			t.Errorf("Disposition = %q, want %q", result.Disposition, "pending")
		}
	})

	t.Run("deterministic gate routes through cloud when provider active", func(t *testing.T) {
		router := &fakeGateRouter{
			hasProvider: true,
			review: &testGateResult{
				Source:      "cloud:structural",
				Score:       95.0,
				Disposition: "APPROVED",
				Summary:     "Cloud evaluation",
			},
		}
		orch := buildOrchestratorWithGateRouter(t, router)

		cr, err := orch.RunGate(context.Background(), "structural", nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		result := fromCoreResult(t, cr)
		// When a cloud provider is active, even deterministic gates route through it.
		if result.Source != "cloud:structural" {
			t.Errorf("Source = %q, want %q", result.Source, "cloud:structural")
		}
		if result.Disposition != "APPROVED" {
			t.Errorf("Disposition = %q, want %q", result.Disposition, "APPROVED")
		}
	})

	t.Run("cloud gate never falls back to local", func(t *testing.T) {
		orch := buildOrchestrator(t, false, testStores{})
		orch.gates.RegisterCloudGates("code-review")

		// Even with no router, cloud gates return error — never "pending".
		_, err := orch.RunGate(context.Background(), "code-review", nil)
		if err == nil {
			t.Fatal("expected error for cloud gate without provider")
		}
	})

	t.Run("unregistered gate returns unknown gate error", func(t *testing.T) {
		orch := buildOrchestrator(t, false, testStores{})

		_, err := orch.RunGate(context.Background(), "nonexistent", nil)
		if err == nil {
			t.Fatal("expected error for unknown gate")
		}
		if !contains(err.Error(), "unknown gate") {
			t.Errorf("error = %q, want mention of 'unknown gate'", err.Error())
		}
	})

	t.Run("cloud gates appear in AvailableGates", func(t *testing.T) {
		registry := newPopulatedRegistry()
		registry.RegisterCloudGates("code-review", "design-review", "plan-review")

		available := registry.AvailableGates()
		// Should contain both deterministic and cloud gates.
		found := make(map[string]bool)
		for _, name := range available {
			found[name] = true
		}
		for _, name := range []string{"code-review", "design-review", "plan-review", "structural", "static", "completeness"} {
			if !found[name] {
				t.Errorf("AvailableGates missing %q", name)
			}
		}
	})

	t.Run("IsCloudGate distinguishes cloud from deterministic", func(t *testing.T) {
		registry := newPopulatedRegistry()
		registry.RegisterCloudGates("code-review")

		if !registry.IsCloudGate("code-review") {
			t.Error("IsCloudGate(code-review) = false, want true")
		}
		if registry.IsCloudGate("structural") {
			t.Error("IsCloudGate(structural) = true, want false")
		}
	})
}

// TestGateResponseMapping verifies that BFF review responses are correctly
// mapped to gate.Finding structs with proper severity, category, message,
// recommendation, and action_class fields.
func TestGateResponseMapping(t *testing.T) {
	t.Run("full finding fields are preserved", func(t *testing.T) {
		cloudFindings := []testFinding{
			{
				Severity:       "CRITICAL",
				Category:       "security",
				Message:        "Hardcoded credentials detected",
				Recommendation: "Move to environment variables or secret manager",
				ActionClass:    "ESCALATE",
			},
			{
				Severity:       "HIGH",
				Category:       "architecture",
				Message:        "Circular dependency between modules",
				Recommendation: "Introduce an interface to break the cycle",
				ActionClass:    "HUMAN_DECISION",
			},
			{
				Severity:       "LOW",
				Category:       "documentation",
				Message:        "Missing function doc comment",
				Recommendation: "Add godoc comment",
				ActionClass:    "AUTO_FIX",
			},
		}

		router := &fakeGateRouter{
			hasProvider: true,
			review: &testGateResult{
				Source:      "cloud:code-review",
				Score:       45.0,
				Disposition: "NEEDS_REVISION",
				Findings:    cloudFindings,
				Summary:     "3 findings: 1 critical, 1 high, 1 low",
			},
		}
		orch := buildOrchestratorWithGateRouter(t, router)
		orch.gates.RegisterCloudGates("code-review")

		cr, err := orch.RunGate(context.Background(), "code-review", nil)
		if err != nil {
			t.Fatalf("RunGate: %v", err)
		}

		result := fromCoreResult(t, cr)
		if len(result.Findings) != 3 {
			t.Fatalf("expected 3 findings, got %d", len(result.Findings))
		}

		// Verify each finding preserves all fields.
		tests := []struct {
			idx            int
			severity       string
			category       string
			message        string
			recommendation string
			actionClass    string
		}{
			{0, "CRITICAL", "security", "Hardcoded credentials detected", "Move to environment variables or secret manager", "ESCALATE"},
			{1, "HIGH", "architecture", "Circular dependency between modules", "Introduce an interface to break the cycle", "HUMAN_DECISION"},
			{2, "LOW", "documentation", "Missing function doc comment", "Add godoc comment", "AUTO_FIX"},
		}

		for _, tt := range tests {
			f := result.Findings[tt.idx]
			if f.Severity != tt.severity {
				t.Errorf("Findings[%d].Severity = %q, want %q", tt.idx, f.Severity, tt.severity)
			}
			if f.Category != tt.category {
				t.Errorf("Findings[%d].Category = %q, want %q", tt.idx, f.Category, tt.category)
			}
			if f.Message != tt.message {
				t.Errorf("Findings[%d].Message = %q, want %q", tt.idx, f.Message, tt.message)
			}
			if f.Recommendation != tt.recommendation {
				t.Errorf("Findings[%d].Recommendation = %q, want %q", tt.idx, f.Recommendation, tt.recommendation)
			}
			if f.ActionClass != tt.actionClass {
				t.Errorf("Findings[%d].ActionClass = %q, want %q", tt.idx, f.ActionClass, tt.actionClass)
			}
		}
	})

	t.Run("score and disposition are preserved", func(t *testing.T) {
		router := &fakeGateRouter{
			hasProvider: true,
			review: &testGateResult{
				Source:      "cloud:design-review",
				Score:       88.5,
				Disposition: "APPROVED",
				Summary:     "Design meets all requirements",
			},
		}
		orch := buildOrchestratorWithGateRouter(t, router)
		orch.gates.RegisterCloudGates("design-review")

		cr, err := orch.RunGate(context.Background(), "design-review", nil)
		if err != nil {
			t.Fatalf("RunGate: %v", err)
		}
		result := fromCoreResult(t, cr)
		if result.Score != 88.5 {
			t.Errorf("Score = %f, want 88.5", result.Score)
		}
		if result.Disposition != "APPROVED" {
			t.Errorf("Disposition = %q, want %q", result.Disposition, "APPROVED")
		}
		if result.Summary != "Design meets all requirements" {
			t.Errorf("Summary = %q, want %q", result.Summary, "Design meets all requirements")
		}
	})

	t.Run("empty findings list is preserved", func(t *testing.T) {
		router := &fakeGateRouter{
			hasProvider: true,
			review: &testGateResult{
				Source:      "cloud:plan-review",
				Score:       100.0,
				Disposition: "APPROVED",
				Findings:    []testFinding{},
			},
		}
		orch := buildOrchestratorWithGateRouter(t, router)
		orch.gates.RegisterCloudGates("plan-review")

		cr, err := orch.RunGate(context.Background(), "plan-review", nil)
		if err != nil {
			t.Fatalf("RunGate: %v", err)
		}
		result := fromCoreResult(t, cr)
		// The conversion path collapses empty-slice findings to nil
		// (semantically equivalent for downstream consumers). Assert
		// "no findings" rather than "empty slice not nil" so the test
		// reflects the contract rather than the conversion-helper
		// implementation detail.
		if len(result.Findings) != 0 {
			t.Errorf("expected 0 findings, got %d", len(result.Findings))
		}
	})

	t.Run("artifact with gate protocol fields is forwarded", func(t *testing.T) {
		router := &fakeGateRouter{
			hasProvider: true,
			review: &testGateResult{
				Source:      "cloud:code-review",
				Score:       80.0,
				Disposition: "APPROVED",
			},
		}
		orch := buildOrchestratorWithGateRouter(t, router)
		orch.gates.RegisterCloudGates("code-review")

		artifact := map[string]any{
			"task_context":  map[string]any{"task_id": "T-99", "status": "in_progress"},
			"process_state": map[string]any{"phase": "code-review"},
			"gate_config":   map[string]any{"strict": true},
		}

		_, err := orch.RunGate(context.Background(), "code-review", artifact)
		if err != nil {
			t.Fatalf("RunGate: %v", err)
		}

		// Verify artifact was passed through to the router.
		if router.lastReq == nil {
			t.Fatal("router did not receive request")
		}
		if router.lastReq.GateName != "code-review" {
			t.Errorf("GateName = %q, want %q", router.lastReq.GateName, "code-review")
		}
		// Artifact should be the map we passed.
		artMap, ok := router.lastReq.Artifact.(map[string]any)
		if !ok {
			t.Fatalf("Artifact type = %T, want map[string]any", router.lastReq.Artifact)
		}
		tc, ok := artMap["task_context"].(map[string]any)
		if !ok {
			t.Fatal("task_context missing from artifact")
		}
		if tc["task_id"] != "T-99" {
			t.Errorf("task_context.task_id = %v, want %q", tc["task_id"], "T-99")
		}
	})

	t.Run("router error is propagated", func(t *testing.T) {
		router := &fakeGateRouter{
			hasProvider: true,
			err:         context.DeadlineExceeded,
		}
		orch := buildOrchestratorWithGateRouter(t, router)
		orch.gates.RegisterCloudGates("code-review")

		_, err := orch.RunGate(context.Background(), "code-review", nil)
		if err == nil {
			t.Fatal("expected error from router")
		}
		if !contains(err.Error(), "deadline") {
			t.Errorf("error = %q, want deadline error", err.Error())
		}
	})
}

// TestCloudGateResponseMapping tests the gate response mapping from
// BFF response format to gate.Finding structs.
func TestCloudGateResponseMapping(t *testing.T) {
	t.Run("maps BFF response to gate.Result", func(t *testing.T) {
		raw := json.RawMessage(`{
			"verdict": "needs_revision",
			"score": 65.0,
			"findings": [
				{
					"severity": "high",
					"category": "security",
					"message": "SQL injection risk",
					"recommendation": "Use parameterized queries",
					"action_class": "AUTO_FIX"
				},
				{
					"severity": "medium",
					"category": "performance",
					"message": "N+1 query pattern",
					"recommendation": "Use eager loading",
					"action_class": "HUMAN_DECISION"
				}
			],
			"summary": "2 findings detected"
		}`)

		// Test via the plugin package's exported function.
		// Import the mapping types from the test perspective.
		// Since we're in the process package, we test the end-to-end flow
		// through the fakeGateRouter which simulates the cloud gate output.
		// Parse the raw response to verify the expected structure.
		var resp struct {
			Verdict  string  `json:"verdict"`
			Score    float64 `json:"score"`
			Findings []struct {
				Severity       string `json:"severity"`
				Category       string `json:"category"`
				Message        string `json:"message"`
				Recommendation string `json:"recommendation"`
				ActionClass    string `json:"action_class"`
			} `json:"findings"`
			Summary string `json:"summary"`
		}
		if err := json.Unmarshal(raw, &resp); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}

		// Map to testFinding structs (simulating what the cloud gate router does).
		findings := make([]testFinding, len(resp.Findings))
		for i, f := range resp.Findings {
			findings[i] = testFinding{
				Severity:       f.Severity,
				Category:       f.Category,
				Message:        f.Message,
				Recommendation: f.Recommendation,
				ActionClass:    f.ActionClass,
			}
		}

		router := &fakeGateRouter{
			hasProvider: true,
			review: &testGateResult{
				Source:      "cloud:code-review",
				Score:       resp.Score,
				Disposition: "NEEDS_REVISION",
				Findings:    findings,
				Summary:     resp.Summary,
			},
		}
		orch := buildOrchestratorWithGateRouter(t, router)
		orch.gates.RegisterCloudGates("code-review")

		cr, err := orch.RunGate(context.Background(), "code-review", nil)
		if err != nil {
			t.Fatalf("RunGate: %v", err)
		}

		result := fromCoreResult(t, cr)
		if result.Disposition != "NEEDS_REVISION" {
			t.Errorf("Disposition = %q, want %q", result.Disposition, "NEEDS_REVISION")
		}
		if len(result.Findings) != 2 {
			t.Fatalf("expected 2 findings, got %d", len(result.Findings))
		}
		if result.Findings[0].Severity != "high" {
			t.Errorf("Findings[0].Severity = %q, want %q", result.Findings[0].Severity, "high")
		}
		if result.Findings[1].ActionClass != "HUMAN_DECISION" {
			t.Errorf("Findings[1].ActionClass = %q, want %q", result.Findings[1].ActionClass, "HUMAN_DECISION")
		}
	})
}

// contains is a test helper that checks if s contains substr.
func contains(s, substr string) bool {
	return len(s) >= len(substr) && searchString(s, substr)
}

func searchString(s, sub string) bool {
	for i := 0; i <= len(s)-len(sub); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
