package gates

import (
	"context"
	"testing"

	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/plugins/weft-local/internal/designapproval"
)

func TestDesignPermissionInput_PreservesAuthoritySource(t *testing.T) {
	for _, source := range []string{"design_review_attestation", "legacy_grandfathered", "structural", "legacy_or_manual", "operator_override"} {
		valid := source == "design_review_attestation" || source == "legacy_grandfathered"
		input := DesignPermissionInput("design", designapproval.Resolution{ApprovalSource: source, ApprovalValid: valid, Rule: "approved_design_required"})
		if input.ApprovalSource != source {
			t.Fatalf("source lost: %+v", input)
		}
		result, err := NewDesignReviewCleanGate().Check(context.Background(), gate.StageOutput{Data: input})
		if err != nil || result.Passed != valid {
			t.Fatalf("source %s validity projected incorrectly: %+v / %v", source, result, err)
		}
	}
}
