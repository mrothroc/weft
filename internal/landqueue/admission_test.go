package landqueue

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	wire "wefthq.dev/weft/core/plugin/daemonproto"
)

type admissionResolver struct {
	engine    EngineEvidence
	engineErr error
	review    wire.LandAdmitResponse
	reviewErr error
}

func (r admissionResolver) policy() AdmissionPolicy {
	return AdmissionPolicy{Resolver: r, Review: r.Review}
}

func (r admissionResolver) Engine(context.Context, Item) (EngineEvidence, error) {
	return r.engine, r.engineErr
}
func (r admissionResolver) Review(context.Context, Item, EngineEvidence) (wire.LandAdmitResponse, error) {
	return r.review, r.reviewErr
}
func admittedEngine() EngineEvidence {
	return EngineEvidence{
		Reference: "finalizer-op-1",
		Source:    wire.GitLandSource{Repository: "repo", Ref: "refs/heads/result", BaseOID: strings.Repeat("1", 40), HeadOID: strings.Repeat("2", 40)},
	}
}

func approvedReview() wire.LandAdmitResponse {
	return wire.LandAdmitResponse{ReviewEvidenceRef: "review-1", Disposition: wire.LandAdmitted}
}

func TestAdmissionAdmitsResolvedEngineAndApprovedReview(t *testing.T) {
	policy := admissionResolver{engine: admittedEngine(), review: approvedReview()}.policy()
	admission, f := policy.Admit(t.Context(), Item{Key: "item-1"})
	if f != nil {
		t.Fatalf("resolved evidence refused: %+v", f)
	}
	if admission.Source != admittedEngine().Source || admission.Reference != "finalizer-op-1" {
		t.Fatalf("admission = %+v", admission)
	}
}

// TestAdmissionEngineEvidenceCheckIsLoadBearing is the mutation-proof case:
// deleting the engine-evidence check in Admit makes this test admit an item
// with no finalizer record, so the test fails rather than passing silently.
func TestAdmissionRefusesItemWithoutFinalizerRecord(t *testing.T) {
	policy := admissionResolver{engineErr: errors.New("no confirmed terminal finalizer record")}.policy()
	admission, f := policy.Admit(t.Context(), Item{Key: "item-2"})
	if !reflect.DeepEqual(admission, Admission{}) {
		t.Fatalf("item without finalizer admitted: %+v", admission)
	}
	if f == nil || f.Outcome != Refused || f.Reason != MissingEngineEvidence {
		t.Fatalf("failure = %+v", f)
	}
	// The refusal names the item, the missing evidence and the next step.
	if !strings.Contains(f.Detail, "item-2") || !strings.Contains(f.Detail, "finalizer") || f.NextStep == "" {
		t.Fatalf("refusal does not name item/evidence/next step: %+v", f)
	}
}

func TestAdmissionRefusesItemWithoutReviewVerdict(t *testing.T) {
	policy := admissionResolver{engine: admittedEngine(), reviewErr: errors.New("no review record")}.policy()
	admission, f := policy.Admit(t.Context(), Item{Key: "item-3"})
	if !reflect.DeepEqual(admission, Admission{}) {
		t.Fatalf("item without review admitted: %+v", admission)
	}
	if f == nil || f.Outcome != Refused || f.Reason != MissingReviewVerdict {
		t.Fatalf("failure = %+v", f)
	}
	if !strings.Contains(f.Detail, "item-3") || !strings.Contains(strings.ToLower(f.Detail), "review") || f.NextStep == "" {
		t.Fatalf("refusal does not name item/evidence/next step: %+v", f)
	}
}

func TestAdmissionRefusesAdverseReviewVerdict(t *testing.T) {
	policy := admissionResolver{engine: admittedEngine(), review: wire.LandAdmitResponse{ReviewEvidenceRef: "review-2", Disposition: wire.LandReviewNotApproved}}.policy()
	if _, f := policy.Admit(t.Context(), Item{Key: "item-4"}); f == nil || f.Outcome != Refused || f.Reason != ReviewNotApproved {
		t.Fatalf("adverse verdict failure = %+v", f)
	}
}
