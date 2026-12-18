package executor

import (
	"context"
	"encoding/json"
	"testing"
)

func TestDisputeInInvocationDigest(t *testing.T) {
	dispute := GateDispute{FindingRef: "eval-1/1", Claim: "wrong", Evidence: []GateDisputeEvidence{{Path: "config.go", Line: 17}}}
	other := GateDispute{FindingRef: "eval-1/1", Claim: "also wrong", Evidence: []GateDisputeEvidence{{Path: "config.go", Line: 17}}}
	if GateDisputeDigest(nil) != "" || GateDisputeDigest([]GateDispute{}) != "" {
		t.Fatal("empty dispute request must have an empty digest")
	}
	if GateDisputeDigest([]GateDispute{dispute}) != GateDisputeDigest([]GateDispute{dispute}) {
		t.Fatal("dispute digest is not deterministic")
	}
	if GateDisputeDigest([]GateDispute{dispute}) == GateDisputeDigest([]GateDispute{other}) {
		t.Fatal("distinct dispute requests share a digest")
	}
	scope, task, state, gate, input, run := "scope", "task", "state", "gate", "input", "run"
	plain := GateInvocationID(scope, task, state, gate, input, run)
	if GateInvocationIDWithDispute(scope, task, state, gate, input, run, "") != plain {
		t.Fatal("empty dispute digest changed the six-part invocation id")
	}
	withDispute := GateInvocationIDWithDispute(scope, task, state, gate, input, run, GateDisputeDigest([]GateDispute{dispute}))
	if withDispute == plain {
		t.Fatal("dispute digest did not participate in invocation identity")
	}

	store := &disputeScopedCheckpointStore{}
	ledger := NewGateInvocationLedger(nil)
	raw := json.RawMessage(`{"root":"/workspace"}`)
	_, plainDispatch, err := ledger.BeginDispatch(context.Background(), GateDispatchRequest{
		Store: store, TaskID: task, RunID: run, State: state, GateNames: []string{gate}, Input: raw,
		Save: func(context.Context) bool { return true },
	})
	if err != nil || plainDispatch == nil {
		t.Fatalf("plain dispatch: %v", err)
	}
	disputeLedger := NewGateInvocationLedger(nil)
	_, disputeDispatch, err := disputeLedger.BeginDispatch(context.Background(), GateDispatchRequest{
		Store: store, TaskID: task, RunID: run, State: state, GateNames: []string{gate}, Input: raw,
		Disputes: []GateDispute{dispute}, Save: func(context.Context) bool { return true },
	})
	if err != nil || disputeDispatch == nil {
		t.Fatalf("dispute dispatch: %v", err)
	}
	plainInv := plainDispatch.current(plainDispatch.order[0])
	disputeInv := disputeDispatch.current(disputeDispatch.order[0])
	if plainInv.InvocationID == disputeInv.InvocationID || disputeInv.DisputeDigest != GateDisputeDigest([]GateDispute{dispute}) {
		t.Fatalf("dispatch identities did not include the dispute request: plain=%+v dispute=%+v", plainInv, disputeInv)
	}
	if plainInv.DisputeDigest != "" {
		t.Fatalf("plain dispatch carried a dispute digest: %+v", plainInv)
	}
}

type disputeScopedCheckpointStore struct{ mockCheckpointStore }

func (*disputeScopedCheckpointStore) InvocationScope() string { return "scope" }
