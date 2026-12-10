package review

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
	coreresult "wefthq.dev/weft/core/result"
	"wefthq.dev/weft/core/timefmt"
)

func TestStructuralClosedShapes(t *testing.T) {
	r := StructuralDesignReviewResult{ReviewScope: "structural", ReviewMethod: "rule_based", ApprovalRequired: true, Disposition: StructuralPreconditionPassed, ChecksRun: []string{"check"}, CheckResults: []StructuralCheck{{Name: "check", Completed: true}}, Findings: []Finding{}}
	receipt := StructuralDesignReceipt{Kind: "design_structural_review", Version: 1, DesignID: "design", DesignUpdatedAt: timefmt.Format(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)), ContentSHA: DesignContentSHA("content"), StructuralDesignReviewResult: &r}
	raw, _ := json.Marshal(r)
	full, _ := json.Marshal(receipt)
	if _, err := StructuralDesignReviewFromCore(&coreresult.Result{Details: raw}); err != nil {
		t.Fatal(err)
	}
	if _, err := DecodeStructuralDesignReceipt(string(full)); err != nil {
		t.Fatal(err)
	}
	if _, err := StructuralDesignReviewFromCore(&coreresult.Result{Details: full}); err == nil {
		t.Error("full receipt accepted as standalone result")
	}
	for _, pair := range [][2]string{{`"content_evaluated":false`, `"content_evaluated":true,"Content_Evaluated":false`}, {`"status_transition":null`, `"status_transition":"approved","Status_Transition":null`}, {`"content_evaluated":false`, `"Content_Evaluated":false`}, {`"status_transition":null`, `"Status_Transition":null`}} {
		t.Run(pair[1], func(t *testing.T) {
			if _, err := StructuralDesignReviewFromCore(&coreresult.Result{Details: []byte(strings.Replace(string(raw), pair[0], pair[1], 1))}); err == nil {
				t.Error("ambiguous standalone accepted")
			}
			if _, err := DecodeStructuralDesignReceipt(strings.Replace(string(full), pair[0], pair[1], 1)); err == nil {
				t.Error("ambiguous full receipt accepted")
			}
		})
	}
}

func TestDesignEvidenceClassification(t *testing.T) {
	for _, raw := range []string{`{"kind":"design_structural_review","Kind":"other"}`, `{"Kind":"other"}`, `{"kind":null}`, `{"kind":1}`, `{"x":{"a":1,"A":2}}`, `null`, `{`} {
		if _, err := DecodeDesignEvidenceKind(raw); err == nil {
			t.Fatalf("invalid classification accepted: %s", raw)
		}
	}
	for _, raw := range []string{`{}`, `{"kind":""}`, `{"kind":"other"}`, `{"kind":"design_structural_review"}`} {
		if _, err := DecodeDesignEvidenceKind(raw); err != nil {
			t.Fatal(err)
		}
	}
}
