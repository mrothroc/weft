package process

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	coreresult "wefthq.dev/weft/core/result"
)

// testFinding is a neutral test-local equivalent of review.Finding.
// JSON tags match the plugin's internalreview.Finding so the encoding is
// byte-compatible with the Details payload produced by review.ToCoreResult.
type testFinding struct {
	Severity       string `json:"severity"`
	Category       string `json:"category"`
	Message        string `json:"message"`
	Recommendation string `json:"recommendation,omitempty"`
	ActionClass    string `json:"action_class,omitempty"`
}

// testGateResult is a neutral test-local equivalent of review.ReviewResult.
// JSON tags match the plugin's internalreview.ReviewResult so the encoding is
// byte-compatible with the Details payload produced by review.ToCoreResult.
type testGateResult struct {
	Source      string        `json:"source"`
	Score       float64       `json:"score"`
	Disposition string        `json:"disposition"`
	Findings    []testFinding `json:"findings"`
	Summary     string        `json:"summary"`
}

// fakeGateRouter implements GateRouter for testing.
type fakeGateRouter struct {
	hasProvider bool
	review      *testGateResult
	err         error
	lastReq     *GateRouteRequest
}

func (f *fakeGateRouter) HasReviewProvider() bool {
	return f.hasProvider
}

func (f *fakeGateRouter) EvaluateGate(ctx context.Context, req *GateRouteRequest) (*coreresult.Result, error) {
	f.lastReq = req
	return toCoreResult(req.GateName, f.review), f.err
}

// toCoreResult lifts a test-author-supplied testGateResult into the neutral
// coreresult.Result envelope. The full testGateResult is marshaled into
// Details so fromCoreResult can round-trip it back.
// nil-safe; returns nil for nil input.
func toCoreResult(gateName string, rr *testGateResult) *coreresult.Result {
	if rr == nil {
		return nil
	}
	details, err := json.Marshal(rr)
	if err != nil {
		return &coreresult.Result{GateName: gateName}
	}
	passed := rr.Disposition == "approved" || rr.Disposition == "APPROVED"
	violations := make([]coreresult.Violation, 0, len(rr.Findings))
	for _, f := range rr.Findings {
		violations = append(violations, coreresult.Violation{
			Type:        f.Category,
			Description: f.Message,
			Severity:    f.Severity,
		})
	}
	return &coreresult.Result{
		Passed:     passed,
		GateName:   gateName,
		Reason:     rr.Summary,
		Violations: violations,
		Details:    details,
	}
}

// fromCoreResult is the symmetric helper for tests that need to assert
// against the rich result envelope returned by Orchestrator.RunGate.
// RunGate returns a neutral *coreresult.Result; this helper decodes it
// back into a testGateResult, falling back to neutral fields when
// Details is empty (e.g. the local "pending" fallback path).
func fromCoreResult(t *testing.T, cr *coreresult.Result) *testGateResult {
	t.Helper()
	if cr == nil {
		return nil
	}
	if len(cr.Details) > 0 {
		var rr testGateResult
		if err := json.Unmarshal(cr.Details, &rr); err == nil {
			// Check if the disposition is a "not yet wired" neutral placeholder.
			if !cr.Passed && len(cr.Violations) == 0 && strings.Contains(cr.Reason, "not yet wired") {
				rr.Disposition = "pending"
			}
			return &rr
		}
	}
	// Fallback: synthesize from neutral fields.
	rr := &testGateResult{
		Source:  cr.GateName,
		Summary: cr.Reason,
	}
	if cr.Passed {
		rr.Disposition = "approved"
	} else if strings.Contains(cr.Reason, "not yet wired") {
		rr.Disposition = "pending"
	} else {
		rr.Disposition = "needs_revision"
	}
	for _, v := range cr.Violations {
		rr.Findings = append(rr.Findings, testFinding{
			Severity: v.Severity,
			Category: v.Type,
			Message:  v.Description,
		})
	}
	return rr
}

func TestOrchestratorPluginGateRoute_ViaRouter(t *testing.T) {
	expectedFindings := []testFinding{
		{Severity: "WARNING", Category: "style", Message: "test finding"},
	}
	expectedResult := &testGateResult{
		Source:      "structural",
		Score:       0.85,
		Disposition: "approved",
		Findings:    expectedFindings,
		Summary:     "1 finding",
	}

	router := &fakeGateRouter{
		hasProvider: true,
		review:      expectedResult,
	}
	orch := buildOrchestratorWithGateRouter(t, router)

	artifact := json.RawMessage(`{"some":"data"}`)
	cr, err := orch.RunGate(context.Background(), "structural", artifact)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	result := fromCoreResult(t, cr)
	// Verify the result came from the router.
	if result.Source != "structural" {
		t.Errorf("expected Source %q, got %q", "structural", result.Source)
	}
	if result.Score != 0.85 {
		t.Errorf("expected Score 0.85, got %f", result.Score)
	}
	if result.Disposition != "approved" {
		t.Errorf("expected Disposition %q, got %q", "approved", result.Disposition)
	}
	if len(result.Findings) != 1 {
		t.Fatalf("expected 1 finding, got %d", len(result.Findings))
	}
	if result.Findings[0].Severity != "WARNING" {
		t.Errorf("expected finding severity WARNING, got %q", result.Findings[0].Severity)
	}

	// Verify the request was passed correctly to the router.
	if router.lastReq == nil {
		t.Fatal("expected router to receive a request")
	}
	if router.lastReq.GateName != "structural" {
		t.Errorf("expected gate name %q in request, got %q", "structural", router.lastReq.GateName)
	}
}

func TestOrchestratorPluginGateRoute_FallbackWhenNoProvider(t *testing.T) {
	router := &fakeGateRouter{
		hasProvider: false,
	}
	orch := buildOrchestratorWithGateRouter(t, router)

	// Should fall back to direct gate invocation (existing behavior).
	cr, err := orch.RunGate(context.Background(), "structural", nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	result := fromCoreResult(t, cr)
	if result.Source != "structural" {
		t.Errorf("expected Source %q, got %q", "structural", result.Source)
	}
	// Direct invocation currently returns "pending" disposition.
	if result.Disposition != "pending" {
		t.Errorf("expected Disposition %q (direct fallback), got %q", "pending", result.Disposition)
	}
}

func TestOrchestratorPluginGateRoute_FallbackWhenNilRouter(t *testing.T) {
	orch := buildOrchestrator(t, false, testStores{})

	// No router set (nil) — should use direct invocation.
	cr, err := orch.RunGate(context.Background(), "structural", nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	result := fromCoreResult(t, cr)
	if result.Source != "structural" {
		t.Errorf("expected Source %q, got %q", "structural", result.Source)
	}
	if result.Disposition != "pending" {
		t.Errorf("expected Disposition %q, got %q", "pending", result.Disposition)
	}
}

func TestOrchestratorPluginGateRoute_UnknownGateWithRouter(t *testing.T) {
	router := &fakeGateRouter{
		hasProvider: true,
		review: &testGateResult{
			Source:      "nonexistent",
			Disposition: "error",
		},
	}
	orch := buildOrchestratorWithGateRouter(t, router)

	// Unknown gate should still be checked against the registry first.
	_, err := orch.RunGate(context.Background(), "nonexistent", nil)
	if err == nil {
		t.Fatal("expected error for unknown gate, got nil")
	}
	if !strings.Contains(err.Error(), "unknown gate") {
		t.Errorf("expected error to mention 'unknown gate', got %q", err.Error())
	}
}

func TestOrchestratorPluginGateRoute_RouterError(t *testing.T) {
	router := &fakeGateRouter{
		hasProvider: true,
		err:         context.DeadlineExceeded,
	}
	orch := buildOrchestratorWithGateRouter(t, router)

	_, err := orch.RunGate(context.Background(), "structural", nil)
	if err == nil {
		t.Fatal("expected error from router, got nil")
	}
	if !strings.Contains(err.Error(), "deadline") {
		t.Errorf("expected deadline error, got %q", err.Error())
	}
}

func TestOrchestratorPluginGateRoute_MatchesDirectInvocation(t *testing.T) {
	// Build two orchestrators: one with router, one without.
	// Both should recognize the same gates.
	orchDirect := buildOrchestrator(t, false, testStores{})

	directCR, directErr := orchDirect.RunGate(context.Background(), "structural", nil)

	// Plugin orchestrator with no provider should produce the same result.
	router := &fakeGateRouter{hasProvider: false}
	orchPlugin := buildOrchestratorWithGateRouter(t, router)
	pluginCR, pluginErr := orchPlugin.RunGate(context.Background(), "structural", nil)

	if directErr != nil || pluginErr != nil {
		t.Fatalf("unexpected errors: direct=%v, plugin=%v", directErr, pluginErr)
	}

	directResult := fromCoreResult(t, directCR)
	pluginResult := fromCoreResult(t, pluginCR)
	if directResult.Source != pluginResult.Source {
		t.Errorf("Source mismatch: direct=%q, plugin=%q", directResult.Source, pluginResult.Source)
	}
	if directResult.Disposition != pluginResult.Disposition {
		t.Errorf("Disposition mismatch: direct=%q, plugin=%q", directResult.Disposition, pluginResult.Disposition)
	}
}
