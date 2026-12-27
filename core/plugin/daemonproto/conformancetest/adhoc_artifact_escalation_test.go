package conformancetest

import (
	"encoding/json"
	"testing"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/process"
)

func TestSignedArtifactEscalation(t *testing.T) {
	i := NewAdhocIssuer(t)
	scope := daemonproto.AdhocAttachmentScope{Audience: "plugin", ProviderNamespace: "ns", StoreID: "store", ProviderPartition: "partition", SourceRoot: "/source"}.Task("task", "life", "1")
	op := i.Operation(scope, "artifact", "")
	r := executor.ArtifactRequest{Version: 1, Phase: "publish", Hook: process.ArtifactHook{Version: 1, Handler: "opaque"}, Binding: executor.ArtifactBinding{Actor: op.ActorID, TaskRef: scope.TaskRef, RunID: op.Run.RunID, Attempt: op.Run.Attempt, Generation: op.LeaseGeneration, Stage: "work", Visit: 1, WorkflowDigest: "sha"}}
	executor.SealArtifactRequest(&r)
	op.OperationID = r.OperationKey
	command := func(v int) json.RawMessage {
		raw, err := json.Marshal(map[string]any{"artifact": r, "artifact_escalation_version": v})
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	op.Command = command(1)
	p := i.Sign(t, op)
	trust := daemonproto.AdhocEffectTrust{Scope: scope, Keys: i.Keys(scope.Audience)}
	if _, err := daemonproto.AuthenticateAdhocEffectReference(p, trust); err != nil {
		t.Fatal(err)
	}
	receipt, err := daemonproto.NewAdhocEffectReceipt(p, "refused", "review stopped")
	if err != nil {
		t.Fatal(err)
	}
	receipt.ArtifactReason = "ARTIFACT_HOOK_FAILED"
	receipt.Event = &executor.EscalationEvent{TaskID: scope.TaskRef, Reason: executor.EscalationReasonHumanReviewRequest, Question: "Proceed?", Options: []string{"Yes", "No"}, Metadata: map[string]string{"review_session_id": "review-42"}}
	for _, historical := range []bool{false, true} {
		raw, err := json.Marshal(daemonproto.AdhocEffectResult{Version: 2, Historical: historical, Receipt: receipt})
		if err != nil {
			t.Fatal(err)
		}
		result, err := daemonproto.DecodeAdhocEffectResult(raw, p)
		if err != nil || result.Receipt.Event == nil || result.Receipt.Event.Question != receipt.Event.Question {
			t.Fatalf("historical=%t: %v", historical, err)
		}
	}
	p.Operation.Command = command(0)
	if _, err := daemonproto.AuthenticateAdhocEffectReference(p, trust); err == nil {
		t.Fatal("selection was not signed")
	}
}
