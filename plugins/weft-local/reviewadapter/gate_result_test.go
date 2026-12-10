package reviewadapter_test

import (
	"strings"
	"testing"

	designgate "wefthq.dev/weft/plugins/weft-local/gates/design"
	pluginreview "wefthq.dev/weft/plugins/weft-local/review"
	"wefthq.dev/weft/plugins/weft-local/reviewadapter"
)

// A design_review result that lacks the structural scope marker must never
// pass the gate: on weft-local, design approval comes only from an
// independent attestation. Without this refusal, a skewed or legacy plugin
// result with an APPROVED disposition would pass the design gate.
func TestGateResultFromCoreResultRefusesNonStructuralDesignReview(t *testing.T) {
	cr := pluginReviewToCoreResultForTest(t, pluginreview.ReviewResult{Disposition: "APPROVED"}, "design_review")
	gr, _, err := reviewadapter.GateResultFromCoreResult("design_review", cr)
	if err == nil {
		t.Fatalf("non-structural APPROVED design_review result was decoded: %+v", gr)
	}
	if gr.Passed {
		t.Fatalf("non-structural design_review result passed the gate: %+v", gr)
	}
	if !strings.Contains(err.Error(), "structural") {
		t.Fatalf("refusal does not explain the structural requirement: %v", err)
	}
}

func TestGateResultFromCoreResultStructuralDesignReviewNeverPasses(t *testing.T) {
	structural, err := runStructuralDesignPipeline(t, designgate.DesignInput{Document: designgate.ParseSections(completeXMLContent)})
	if err != nil {
		t.Fatal(err)
	}
	cr, err := structural.ToCoreResult("design_review")
	if err != nil {
		t.Fatal(err)
	}
	gr, _, err := reviewadapter.GateResultFromCoreResult("design_review", cr)
	if err != nil {
		t.Fatal(err)
	}
	if gr.Reason == "" || gr.Reason != cr.Reason {
		t.Fatalf("structural reason = %q, want %q", gr.Reason, cr.Reason)
	}
	if gr.Passed {
		t.Fatalf("structural design review passed the gate: %+v", gr)
	}
	explained := false
	for _, v := range gr.Violations {
		if v.Type == "attestation_required" && v.Description != "" {
			explained = true
		}
	}
	if !explained {
		t.Fatalf("failed design gate gives no reason: %+v", gr.Violations)
	}
}

// Other gates keep the generic mapping: an APPROVED non-design result passes.
func TestGateResultFromCoreResultNonDesignGateKeepsDisposition(t *testing.T) {
	cr := pluginReviewToCoreResultForTest(t, pluginreview.ReviewResult{Disposition: "APPROVED", Summary: "review passed"}, "code_review")
	gr, disposition, err := reviewadapter.GateResultFromCoreResult("code_review", cr)
	if err != nil {
		t.Fatal(err)
	}
	if !gr.Passed || disposition != "APPROVED" || gr.Reason != "review passed" {
		t.Fatalf("approved code_review result: passed=%v disposition=%q reason=%q", gr.Passed, disposition, gr.Reason)
	}
}
