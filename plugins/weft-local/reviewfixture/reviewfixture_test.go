package reviewfixture

import (
	"reflect"
	"testing"

	coreresult "wefthq.dev/weft/core/result"
	pluginreview "wefthq.dev/weft/plugins/weft-local/review"
)

func TestToCoreResult_NilInput(t *testing.T) {
	if got := ToCoreResult("design-review", nil); got != nil {
		t.Fatalf("ToCoreResult(nil) = %#v, want nil", got)
	}
}

func TestFromCoreResult_NilInput(t *testing.T) {
	if got := FromCoreResult(nil); got != nil {
		t.Fatalf("FromCoreResult(nil) = %#v, want nil", got)
	}
}

func TestReviewFixture_RoundTripPopulatedResult(t *testing.T) {
	original := &pluginreview.ReviewResult{
		Source:      "cloud:design-review",
		Score:       0.91,
		Disposition: pluginreview.DispositionApproved,
		Findings: []pluginreview.Finding{
			{
				Severity:       "LOW",
				Category:       "completeness",
				File:           "design.md",
				Line:           12,
				Message:        "missing edge case",
				Recommendation: new("cover retry behavior"),
				TaskID:         "task-123",
				Source:         "artifact",
				ActionClass:    "AUTO_FIX",
			},
		},
		OutOfScopeConcerns: []pluginreview.OutOfScopeConcern{
			{
				Area:           "deployment",
				Description:    "deployment notes omitted",
				WhyNotAFinding: "not required by this review",
			},
		},
		InScopeSummary: "approved with one note",
		Summary:        "legacy summary",
		Usage: &pluginreview.Usage{
			PromptTokens:     10,
			CompletionTokens: 5,
			TotalTokens:      15,
			Model:            "test-model",
		},
	}

	cr := ToCoreResult("design-review", original)
	if cr == nil {
		t.Fatal("ToCoreResult returned nil")
	}
	if !cr.Passed {
		t.Fatal("core result Passed = false, want true")
	}
	if cr.GateName != "design-review" {
		t.Fatalf("GateName = %q, want %q", cr.GateName, "design-review")
	}
	if cr.Reason != "approved with one note" {
		t.Fatalf("Reason = %q, want in-scope summary", cr.Reason)
	}
	if len(cr.Violations) != 1 {
		t.Fatalf("Violations len = %d, want 1", len(cr.Violations))
	}

	roundTripped := FromCoreResult(cr)
	if roundTripped == nil {
		t.Fatal("FromCoreResult returned nil")
	}
	if !reflect.DeepEqual(roundTripped, original) {
		t.Fatalf("round trip mismatch:\n got: %#v\nwant: %#v", roundTripped, original)
	}
}

func TestFromCoreResult_NeutralOnlyFallback(t *testing.T) {
	cr := &coreresult.Result{
		Passed:   false,
		GateName: "acceptance-check",
		Reason:   "gate blocked",
	}

	got := FromCoreResult(cr)
	if got == nil {
		t.Fatal("FromCoreResult returned nil")
	}
	if got.Source != "acceptance-check" {
		t.Fatalf("Source = %q, want %q", got.Source, "acceptance-check")
	}
	if got.Summary != "gate blocked" {
		t.Fatalf("Summary = %q, want %q", got.Summary, "gate blocked")
	}
	if got.Disposition != pluginreview.DispositionNeedsRevision {
		t.Fatalf("Disposition = %q, want %q", got.Disposition, pluginreview.DispositionNeedsRevision)
	}
}

func TestFromCoreResult_MapsViolationsToFindings(t *testing.T) {
	cr := &coreresult.Result{
		Passed:   false,
		GateName: "code-review",
		Reason:   "compile failed",
		Violations: []coreresult.Violation{
			{
				Type:        "correctness",
				Description: "compile error",
				Severity:    "HIGH",
			},
		},
	}

	got := FromCoreResult(cr)
	if got == nil {
		t.Fatal("FromCoreResult returned nil")
	}
	if len(got.Findings) != 1 {
		t.Fatalf("Findings len = %d, want 1", len(got.Findings))
	}
	finding := got.Findings[0]
	if finding.Category != "correctness" {
		t.Fatalf("Category = %q, want %q", finding.Category, "correctness")
	}
	if finding.Message != "compile error" {
		t.Fatalf("Message = %q, want %q", finding.Message, "compile error")
	}
	if finding.Severity != "HIGH" {
		t.Fatalf("Severity = %q, want %q", finding.Severity, "HIGH")
	}
}
