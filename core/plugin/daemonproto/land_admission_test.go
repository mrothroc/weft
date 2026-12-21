package daemonproto

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/timefmt"
)

func TestLandReviewStopRequiresHumanReceipt(t *testing.T) {
	stop := LandReviewStop{Reason: executor.EscalationReasonHumanReviewRequest, Gate: "verification", EventDigest: strings.Repeat("a", 64)}
	req := LandAdmitRequest{ReviewRef: "review", RunEvidence: LandRunEvidence{ReceiptRef: "op", Stop: &stop}}
	a := LandAcceptance{ReviewRef: req.ReviewRef, Operation: "op", Reviewer: "reader", Kind: "human", ReviewedAt: timefmt.Format(time.Now()), Stop: stop, Waived: []string{}}
	decode := func(proof *LandAcceptance) error {
		raw, err := json.Marshal(LandAdmitResponse{Disposition: LandAdmitted, AdmissionRef: "pin", ReviewEvidenceRef: req.ReviewRef, EngineEvidenceRef: "op", Acceptance: proof})
		if err != nil {
			t.Fatal(err)
		}
		_, err = DecodeLandAdmitResponse(raw, req)
		return err
	}
	if err := decode(&a); err != nil {
		t.Fatal(err)
	}
	if decode(nil) == nil {
		t.Fatal("legacy response admitted a review stop")
	}
	for name, change := range map[string]func(*LandAcceptance){
		"agent":             func(x *LandAcceptance) { x.Kind = "agent" },
		"waiver":            func(x *LandAcceptance) { x.Waived = []string{"verification"} },
		"missing actor":     func(x *LandAcceptance) { x.Reviewer = "" },
		"missing timestamp": func(x *LandAcceptance) { x.ReviewedAt = "" },
		"other gate":        func(x *LandAcceptance) { x.Stop.Gate = "other" },
		"other operation":   func(x *LandAcceptance) { x.Operation = "other" },
	} {
		x := a
		change(&x)
		if decode(&x) == nil {
			t.Errorf("accepted %s", name)
		}
	}
	req.RunEvidence.Stop = nil
	if decode(&a) == nil {
		t.Fatal("review-stop response substituted for completion")
	}
}
