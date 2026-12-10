package review

import (
	"encoding/json"
	"testing"
)

func TestDecodeStructuralDesignReceipt_ValidatesPassAndNegativeEvidence(t *testing.T) {
	base := StructuralDesignReceipt{Kind: "design_structural_review", Version: 1, DesignID: "design",
		ContentSHA: DesignContentSHA("exact bytes"), DesignUpdatedAt: "2026-01-01T00:00:00.000000000Z",
		StructuralDesignReviewResult: &StructuralDesignReviewResult{ReviewScope: "structural", ReviewMethod: "rule_based", ApprovalRequired: true,
			Disposition: StructuralPreconditionPassed, ChecksRun: []string{"mechanical"}, CheckResults: []StructuralCheck{{Name: "mechanical", Completed: true}}, Findings: []Finding{}}}
	raw, err := json.Marshal(base)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := DecodeStructuralDesignReceipt(string(raw))
	if err != nil || decoded.RequirePass() != nil {
		t.Fatalf("valid structural pass unreadable: %+v / %v", decoded, err)
	}
	for _, tc := range []struct {
		name   string
		change func(map[string]any)
	}{
		{"version", func(o map[string]any) { o["version"] = 2 }},
		{"kind", func(o map[string]any) { o["kind"] = "design_operator_override" }},
		{"score", func(o map[string]any) { o["score"] = 100 }},
		{"missing-null-transition", func(o map[string]any) { delete(o, "status_transition") }},
		{"transition", func(o map[string]any) { o["status_transition"] = "ready_for_implementation" }},
		{"hash", func(o map[string]any) { o["content_sha"] = "bad" }},
		{"timestamp", func(o map[string]any) { o["design_updated_at"] = "2026-01-01T00:00:00Z" }},
		{"incomplete-check", func(o map[string]any) { o["check_results"] = []any{} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var object map[string]any
			if err := json.Unmarshal(raw, &object); err != nil {
				t.Fatal(err)
			}
			tc.change(object)
			mutated, err := json.Marshal(object)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := DecodeStructuralDesignReceipt(string(mutated)); err == nil {
				t.Fatal("invalid structural receipt decoded as qualifying evidence")
			}
		})
	}
	decoded.Disposition = DispositionNeedsRevision
	if err := decoded.RequirePass(); err == nil {
		t.Fatal("negative receipt qualified")
	}
	decoded.Disposition = StructuralPreconditionPassed
	for _, severity := range []string{"CRITICAL", "MEDIUM", "unknown", ""} {
		decoded.Findings = []Finding{{Severity: severity, Message: "blocking or unknown"}}
		if err := decoded.RequirePass(); err == nil {
			t.Fatalf("finding %q granted structural pass", severity)
		}
	}
}

func TestStructuralDesignReceiptRequirePassSeveritySet(t *testing.T) {
	for _, tc := range []struct {
		severity string
		pass     bool
	}{
		{"INFO", true}, {" info ", true}, {"LOW", true}, {" low\t", true}, {"SUGGESTION", true}, {" suggestion ", true},
		{"MEDIUM", false}, {" medium ", false}, {"HIGH", false}, {" high ", false}, {"CRITICAL", false}, {" critical ", false}, {"WARNING", false}, {"warning", false}, {"", false}, {" ", false}, {"unknown", false},
	} {
		t.Run(tc.severity, func(t *testing.T) {
			r := &StructuralDesignReceipt{StructuralDesignReviewResult: &StructuralDesignReviewResult{Disposition: StructuralPreconditionPassed, Findings: []Finding{{Severity: tc.severity}}}}
			if err := r.RequirePass(); (err == nil) != tc.pass {
				t.Fatalf("severity %q: pass=%t error=%v", tc.severity, tc.pass, err)
			}
		})
	}
}
