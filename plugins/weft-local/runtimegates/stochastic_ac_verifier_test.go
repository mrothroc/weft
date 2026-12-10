package runtimegates

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"

	coreresult "wefthq.dev/weft/core/result"
	"wefthq.dev/weft/internal/process"
	acceptancegate "wefthq.dev/weft/plugins/weft-local/internal/gates/acceptance"
	"wefthq.dev/weft/plugins/weft-local/review"
)

// stubGateRouter is a process.GateRouter that returns a canned
// review.ReviewResult, lifted into the neutral envelope via
// review.ToCoreResult, so the verifier's conversion of review.Usage
// into acceptance.Usage can be asserted directly. (The neutral wire
// envelope was adopted when GateRouter.EvaluateGate
// flipped to *coreresult.Result.)
type stubGateRouter struct {
	hasReview bool
	result    *review.ReviewResult
	err       error
}

func (s *stubGateRouter) HasReviewProvider() bool { return s.hasReview }

func (s *stubGateRouter) EvaluateGate(_ context.Context, req *process.GateRouteRequest) (*coreresult.Result, error) {
	if s.result == nil {
		return nil, s.err
	}
	cr, encErr := review.ToCoreResult(*s.result, req.GateName)
	if encErr != nil {
		return nil, encErr
	}
	return &cr, s.err
}

// TestStochasticACVerifier_Verify_ReturnsPopulatedUsage verifies the
// core result Details → review.ReviewResult.Usage → acceptance.Usage chain:
// when the underlying router returns a review.ReviewResult carrying Usage,
// Verify must convert and return it (not nil) so callers can emit non-zero
// token telemetry.
func TestStochasticACVerifier_Verify_ReturnsPopulatedUsage(t *testing.T) {
	router := &stubGateRouter{
		hasReview: true,
		result: &review.ReviewResult{
			Source:      "remote:acceptance_check",
			Disposition: review.DispositionApproved,
			Usage: &review.Usage{
				PromptTokens:     1200,
				CompletionTokens: 340,
				TotalTokens:      1540,
				Model:            "claude-sonnet-4",
			},
		},
	}
	v := NewStochasticACVerifier(router)
	findings, usage, err := v.Verify(context.Background(), acceptancegate.StochasticInput{
		Root:               t.TempDir(),
		AcceptanceCriteria: "the API returns 200",
		TaskID:             "t-1",
	})
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if len(findings) != 0 {
		t.Errorf("expected no findings on approved result, got %+v", findings)
	}
	if usage == nil {
		t.Fatalf("expected non-nil Usage when review.ReviewResult.Usage is populated")
	}
	if usage.PromptTokens != 1200 {
		t.Errorf("PromptTokens = %d, want 1200", usage.PromptTokens)
	}
	if usage.CompletionTokens != 340 {
		t.Errorf("CompletionTokens = %d, want 340", usage.CompletionTokens)
	}
	if usage.TotalTokens != 1540 {
		t.Errorf("TotalTokens = %d, want 1540", usage.TotalTokens)
	}
	if usage.Model != "claude-sonnet-4" {
		t.Errorf("Model = %q, want %q", usage.Model, "claude-sonnet-4")
	}
}

// TestStochasticACVerifier_Verify_NilUsage_BackwardCompat verifies the
// backward-compat contract: when the router returns a review.ReviewResult
// with no Usage, Verify must return a nil Usage so existing telemetry
// callers continue to log zeros without dereferencing a nil pointer.
func TestStochasticACVerifier_Verify_NilUsage_BackwardCompat(t *testing.T) {
	router := &stubGateRouter{
		hasReview: true,
		result: &review.ReviewResult{
			Source:      "cloud:acceptance_check",
			Disposition: review.DispositionApproved,
		},
	}
	v := NewStochasticACVerifier(router)
	_, usage, err := v.Verify(context.Background(), acceptancegate.StochasticInput{
		Root:               t.TempDir(),
		AcceptanceCriteria: "the API returns 200",
	})
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if usage != nil {
		t.Errorf("expected nil Usage when upstream omits it, got %+v", usage)
	}
}

func TestReviewUsage_LegacyCostDoesNotSurface(t *testing.T) {
	var rr review.ReviewResult
	if err := json.Unmarshal([]byte(`{"source":"remote:acceptance_check","disposition":"APPROVED","usage":{"prompt_tokens":12,"completion_tokens":3,"total_tokens":15,"model":"review-model","cost_usd":9.87,"cost_known":true}}`), &rr); err != nil {
		t.Fatal(err)
	}
	v := NewStochasticACVerifier(&stubGateRouter{hasReview: true, result: &rr})
	_, usage, err := v.Verify(context.Background(), acceptancegate.StochasticInput{Root: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	output, err := json.Marshal(usage)
	if err != nil {
		t.Fatal(err)
	}
	if usage == nil || usage.TotalTokens != 15 {
		t.Fatalf("token usage lost: %s", output)
	}
	if strings.Contains(string(output), "cost") {
		t.Errorf("gate usage leaks supplier cost: %s", output)
	}
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	emitTelemetry("task", true, "APPROVED", "APPROVED", 0)
	if strings.Contains(logs.String(), "cost") {
		t.Errorf("telemetry leaks supplier cost: %s", logs.String())
	}
	if !strings.Contains(logs.String(), "acceptance_check gate completed") {
		t.Fatal("missing telemetry")
	}
}
