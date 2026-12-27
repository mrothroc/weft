package daemonproto

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestFixReserveContract(t *testing.T) {
	p, _, _, now := referenceFixture(t)
	op := &p.Operation
	op.Run.PredecessorRunID = "previous"
	q := FixQuery{Version: 1, Attachment: op.Scope.Attachment(), Task: op.Scope.TaskRef, Branch: "refs/heads/weft/lease/" + strings.Repeat("a", 32), Process: "fixture", Fingerprint: strings.Repeat("d", 64)}
	position := FixPosition{Query: q, Scope: op.Scope, Updated: now, Completion: "row", RunID: "previous", Base: strings.Repeat("a", 40), Head: strings.Repeat("b", 40), Entry: "start", Stage: "work", Action: "execute"}
	cmd := TaskAdhocCommand{ClaimPolicy: &AdhocClaimPolicy{Version: 1}, ExpectedUpdatedAt: &now, Fix: &FixPrecondition{Position: position, Operation: "prior", Feedback: strings.Repeat("a", 64)}}
	set := func() {
		raw, err := json.Marshal(cmd)
		if err != nil {
			t.Fatal(err)
		}
		op.Command = raw
	}
	set()
	if _, err := DecodeAdhocOperationCommand(*op); err != nil {
		t.Fatal(err)
	}
	r, err := NewAdhocEffectReceipt(p, "reserved", "")
	if err != nil {
		t.Fatal(err)
	}
	r.ClaimResult = &AdhocClaimResult{Version: 1, Performed: true, Assessment: &ClaimAssessment{Outcome: "verdict", Reason: "reason"}}
	if validAdhocReceipt(r, p) {
		t.Fatal("accepted missing acknowledgment")
	}
	r.Fix = &FixAck{Version: 1, History: "reopen"}
	if !validAdhocReceipt(r, p) {
		t.Fatal("rejected acknowledgment")
	}
	op.Run.PredecessorRunID = "another"
	if _, err := DecodeAdhocOperationCommand(*op); err == nil {
		t.Fatal("accepted different predecessor")
	}
	op.Run.PredecessorRunID = "previous"
	cmd.Fix.Feedback = "bad"
	set()
	if _, err := DecodeAdhocOperationCommand(*op); err == nil {
		t.Fatal("accepted invalid digest")
	}
}
