package daemonproto

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestStageRecoveryCommandsAreExclusive(t *testing.T) {
	p, _, _, _ := referenceFixture(t)
	op := p.Operation
	op.Run.Placement = "adhoc"
	op.Run.PredecessorRunID = "prior"
	now := time.Now()
	digest := strings.Repeat("a", 64)
	reserve := TaskAdhocCommand{ExpectedUpdatedAt: &now, RecoverFailure: "failure", RecoveryDigest: digest, ClaimPolicy: &AdhocClaimPolicy{Version: 1}}
	failure := TaskAdhocCommand{Message: "engine failed", Crash: &StageCrash{Stage: "review", Anchor: "create", Visit: 2, Revision: 4, Engine: "native", PublicationKey: "publication", SessionHash: digest, DescriptorHash: digest}}
	check := func(kind string, c TaskAdhocCommand, want bool) {
		t.Helper()
		op.Kind = kind
		raw, err := json.Marshal(c)
		if err != nil {
			t.Fatal(err)
		}
		op.Command = raw
		if _, err := DecodeAdhocOperationCommand(op); (err == nil) != want {
			t.Fatalf("%s %s: %v", kind, raw, err)
		}
	}
	check("reserve", reserve, true)
	check("fail", failure, true)
	check("state", reserve, false)
	check("complete", failure, false)
	failure.Crash.SessionHash = ""
	check("fail", failure, false)
	reserve.ClaimPolicy.Handoff = &ClaimHandoff{Actor: "another", Reason: "transfer"}
	check("reserve", reserve, false)
	reserve.ClaimPolicy.Handoff = nil
	op.Run.PredecessorRunID = ""
	check("reserve", reserve, false)
}
