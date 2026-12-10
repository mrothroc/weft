package model

import "testing"

// TestReviewConstants verifies the canonical ReviewType*/ReviewVerdict*
// constants hold their wire-stable string values. Moved here from
// internal/model/model_test.go when the host alias bridge
// at internal/model/review_result.go was deleted; the canonical declarations
// have lived in plugins/weft-local/internal/model since an earlier refactor.
func TestReviewConstants(t *testing.T) {
	if ReviewTypeDesign != "design" {
		t.Errorf("ReviewTypeDesign = %q", ReviewTypeDesign)
	}
	if ReviewTypeCode != "code" {
		t.Errorf("ReviewTypeCode = %q", ReviewTypeCode)
	}
	if ReviewTypePlan != "plan" {
		t.Errorf("ReviewTypePlan = %q", ReviewTypePlan)
	}
	if ReviewVerdictApproved != "approved" {
		t.Errorf("ReviewVerdictApproved = %q", ReviewVerdictApproved)
	}
	if ReviewVerdictNeedsRevision != "needs_revision" {
		t.Errorf("ReviewVerdictNeedsRevision = %q", ReviewVerdictNeedsRevision)
	}
	if ReviewVerdictEscalate != "escalate" {
		t.Errorf("ReviewVerdictEscalate = %q", ReviewVerdictEscalate)
	}
	if ReviewVerdictRejected != "rejected" {
		t.Errorf("ReviewVerdictRejected = %q", ReviewVerdictRejected)
	}
}
