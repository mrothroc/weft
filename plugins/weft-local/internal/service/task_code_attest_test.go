package service

import (
	"errors"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/reviewchain"
)

func TestAttestTaskSharedIndependence(t *testing.T) {
	policy := reviewchain.DefaultPolicy()
	policy.ImplementerModels = []string{"author-model"}
	policy.Reviewers[0].ID = "structural"
	for _, tc := range []struct{ name, modelID, want string }{
		{" Owner ", "judge", "reviewer_is_claimant"},
		{"reader", "author-model", "implementer_model"},
		{"STRUCTURAL", "judge", "reviewer_is_static"},
		{"reader", "judge", ""},
	} {
		cmd := CodeAttestCommand{ReviewerID: tc.name, ReviewerKind: "agent", Model: tc.modelID, Policy: policy}
		err := checkTaskReviewer(cmd, model.Task{ClaimedBy: "owner"}, "author")
		if tc.want == "" && err == nil {
			continue
		}
		var refusal *CodeAttestationRefusal
		if !errors.As(err, &refusal) || refusal.Rule != tc.want || !errors.Is(err, model.ErrForbidden) {
			t.Fatalf("%+v: %v", tc, err)
		}
	}
}
