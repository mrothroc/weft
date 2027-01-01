package daemonproto

import (
	"encoding/json"
	"testing"
)

func TestReserveClaimContract(t *testing.T) {
	p, trust, _, _ := referenceFixture(t)
	legacy, err := NewAdhocEffectReceipt(p, "reserved", "")
	if err != nil || !validAdhocReceipt(legacy, p) {
		t.Fatal("legacy reserve", err)
	}
	for _, raw := range []string{
		`{"claim_policy":null}`, `{"claim_policy":{"version":2}}`,
		`{"claim_policy":{"version":1,"handoff":{"actor":"a"}}}`,
		`{"claim_policy":{"version":1,"handoff":{"actor":"a","reason":" "}}}`,
	} {
		p.Operation.Command = json.RawMessage(raw)
		if _, err := DecodeAdhocOperationCommand(p.Operation); err == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
	p.Operation.Command = json.RawMessage(`{"claim_policy":{"version":1,"handoff":{"actor":"a","reason":"r"}}}`)
	if _, err := DecodeAdhocOperationCommand(p.Operation); err != nil {
		t.Fatal(err)
	}
	if _, err := AuthenticateAdhocEffectReference(p, trust); err == nil {
		t.Fatal("unsigned handoff accepted")
	}
	if validAdhocReceipt(legacy, p) {
		t.Fatal("missing promised result accepted")
	}
	r := legacy
	r.ClaimResult = &AdhocClaimResult{Version: 1}
	if validAdhocReceipt(r, p) {
		t.Fatal("unperformed handoff accepted")
	}
	r.ClaimResult.Performed = true
	r.ClaimResult.Assessment = &ClaimAssessment{Outcome: "verdict", Reason: "reason"}
	if !validAdhocReceipt(r, p) {
		t.Fatal("valid claim receipt rejected")
	}
	p.Operation.Kind = "activate"
	if _, err := DecodeAdhocOperationCommand(p.Operation); err == nil {
		t.Fatal("handoff outside reserve")
	}
}
