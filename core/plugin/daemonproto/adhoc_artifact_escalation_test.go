package daemonproto

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/process"
)

func publicationFixture(t *testing.T, selected bool) (AdhocEffectParams, AdhocEffectResult) {
	t.Helper()
	p, _, key, _ := referenceFixture(t)
	op := &p.Operation
	op.Kind, op.Mode, op.BindingPhase = "artifact", "active", "active"
	r := executor.ArtifactRequest{Version: 1, Phase: "publish", Hook: process.ArtifactHook{Version: 1, Handler: "opaque"}, Binding: executor.ArtifactBinding{Actor: op.ActorID, TaskRef: op.Scope.TaskRef, RunID: op.Run.RunID, Attempt: op.Run.Attempt, Generation: op.LeaseGeneration, Stage: "work", Visit: 1, WorkflowDigest: "sha"}}
	executor.SealArtifactRequest(&r)
	op.OperationID = r.OperationKey
	cmd := map[string]any{"artifact": r}
	if selected {
		cmd["artifact_escalation_version"] = 1
	}
	op.Command = publicationJSON(t, cmd)
	c := p.Reference.Claims
	c.AdhocEffectBinding = op.AdhocEffectBinding
	var err error
	c.RequestDigest, err = DispatchRequestDigest(publicationJSON(t, op))
	if err != nil {
		t.Fatal(err)
	}
	p.Reference, err = SignAdhocEffectReference(c, key)
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := NewAdhocEffectReceipt(p, "refused", "review stopped")
	if err != nil {
		t.Fatal(err)
	}
	receipt.ArtifactReason = "ARTIFACT_HOOK_FAILED"
	receipt.Event = &executor.EscalationEvent{TaskID: op.Scope.TaskRef, Reason: executor.EscalationReasonHumanReviewRequest, Question: "Café or tea?", Options: []string{"Café", "Tea"}, Metadata: map[string]string{"review_session_id": "review-42"}}
	return p, AdhocEffectResult{Version: 2, Receipt: receipt}
}
func publicationJSON(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
func TestAdhocArtifactEscalationReceipt(t *testing.T) {
	p, r := publicationFixture(t, true)
	for _, history := range []bool{false, true} {
		r.Historical = history
		got, err := DecodeAdhocEffectResult(publicationJSON(t, r), p)
		if err != nil {
			t.Fatalf("selected publish with question: %v", err)
		}
		e := got.Receipt.Event
		if got.Historical != history || got.Receipt.Phase != "refused" || got.Receipt.Artifact != nil || e == nil || e.Question != r.Receipt.Event.Question || !slices.Equal(e.Options, r.Receipt.Event.Options) || e.Metadata["review_session_id"] != "review-42" {
			t.Fatal("lost review request")
		}
	}
}
func TestAdhocArtifactReceiptWithoutQuestion(t *testing.T) {
	for _, selected := range []bool{false, true} {
		p, r := publicationFixture(t, selected)
		r.Receipt.Event = nil
		for _, reason := range strings.Fields("ARTIFACT_VERDICT_INVALID ARTIFACT_STAGE_POLICY_UNAVAILABLE ARTIFACT_MISSING ARTIFACT_EMPTY ARTIFACT_DECLARATION_INVALID ARTIFACT_PATH_INVALID ARTIFACT_PATH_UNSAFE ARTIFACT_TOO_LARGE ARTIFACT_NOT_REGULAR ARTIFACT_MALFORMED ARTIFACT_CHANGED ARTIFACT_READ_FAILED ARTIFACT_PLATFORM_UNSUPPORTED ARTIFACT_BINDING_INVALID ARTIFACT_IDENTITY_MISMATCH ARTIFACT_REVISION_CONFLICT ARTIFACT_HOOK_UNAVAILABLE ARTIFACT_HOOK_VERSION_UNSUPPORTED ARTIFACT_HOOK_FAILED ARTIFACT_LIFECYCLE_REFUSED ARTIFACT_ACK_MISMATCH ARTIFACT_HOOK_OUTCOME_UNKNOWN") {
			r.Receipt.ArtifactReason = reason
			if _, err := DecodeAdhocEffectResult(publicationJSON(t, r), p); err != nil {
				t.Fatalf("selected=%t reason=%s: %v", selected, reason, err)
			}
		}
		for _, reason := range []string{"", "unknown"} {
			r.Receipt.ArtifactReason = reason
			if _, err := DecodeAdhocEffectResult(publicationJSON(t, r), p); err == nil {
				t.Fatal("accepted unknown reason")
			}
		}
		r.Receipt.ArtifactReason = "ARTIFACT_HOOK_FAILED"
		r.Receipt.Refusal = ""
		if _, err := DecodeAdhocEffectResult(publicationJSON(t, r), p); err == nil {
			t.Fatal("missing refusal")
		}
		c, err := DecodeTaskAdhocCommand(p.Operation.Command)
		if err != nil {
			t.Fatal(err)
		}
		a := c.Artifact
		r.Receipt.Phase = "active"
		r.Receipt.ArtifactReason = ""
		r.Receipt.Artifact = &executor.ArtifactAck{Version: 1, Phase: a.Phase, Binding: a.Binding, OperationKey: a.OperationKey, InputDigest: a.InputDigest, StoredRef: "ref", Revision: "v", Receipt: "receipt", Review: "approved", LifecycleAcknowledged: true, LifecycleSatisfied: true}
		if _, err := DecodeAdhocEffectResult(publicationJSON(t, r), p); err != nil {
			t.Fatal(err)
		}
		r.Receipt.Artifact.InputDigest = "wrong"
		if _, err := DecodeAdhocEffectResult(publicationJSON(t, r), p); err == nil {
			t.Fatal("accepted wrong digest")
		}
	}
}
func TestAdhocArtifactEscalationInvalid(t *testing.T) {
	p, r := publicationFixture(t, false)
	_, err := DecodeAdhocEffectResult(publicationJSON(t, r), p)
	expectReferenceKind(t, err, "adhoc_reference_reused")
	p, r = publicationFixture(t, true)
	if _, err := DecodeAdhocEffectResult(publicationJSON(t, r), p); err != nil {
		t.Fatalf("positive control: %v", err)
	}
	for name, mutate := range map[string]func(*AdhocEffectReceipt){
		"extra metadata": func(r *AdhocEffectReceipt) { r.Event.Metadata["trace"] = "x" },
		"blank id":       func(r *AdhocEffectReceipt) { r.Event.Metadata["review_session_id"] = " " },
		"missing":        func(r *AdhocEffectReceipt) { r.Event.Metadata = nil },
		"blank":          func(r *AdhocEffectReceipt) { r.Event.Question = " " },
		"long":           func(r *AdhocEffectReceipt) { r.Event.Question = strings.Repeat("a", 513) },
		"control":        func(r *AdhocEffectReceipt) { r.Event.Options[1] = "x\ny" },
		"empty":          func(r *AdhocEffectReceipt) { r.Event.Options = nil },
		"many":           func(r *AdhocEffectReceipt) { r.Event.Options = slices.Repeat(r.Event.Options, 9) },
		"wrong task":     func(r *AdhocEffectReceipt) { r.Event.TaskID = "other" },
		"reason":         func(r *AdhocEffectReceipt) { r.Event.Reason = "other" },
		"target":         func(r *AdhocEffectReceipt) { r.Event.TargetEngine = "other" },
		"diagnostic":     func(r *AdhocEffectReceipt) { r.Event.Diagnostic = &executor.FailureDiagnostic{} },
		"budget":         func(r *AdhocEffectReceipt) { r.Event.RevisionBudget = 1 },
		"count":          func(r *AdhocEffectReceipt) { r.Event.RevisionCount = 1 },
		"spec":           func(r *AdhocEffectReceipt) { r.Event.TaskSpec = json.RawMessage("{}") },
		"history":        func(r *AdhocEffectReceipt) { r.Event.GateHistory = []executor.GateAttempt{{}} },
		"dehydration":    func(r *AdhocEffectReceipt) { r.Event.Dehydration = &executor.DehydrationPayload{} },
		"rewrite":        func(r *AdhocEffectReceipt) { r.RefusalKind = RefusalKindArtifactOutputRewrite },
		"claim":          func(r *AdhocEffectReceipt) { r.ClaimResult = &AdhocClaimResult{} },
		"ack":            func(r *AdhocEffectReceipt) { r.Artifact = &executor.ArtifactAck{} },
		"failure":        func(r *AdhocEffectReceipt) { r.ArtifactReason = "ARTIFACT_VERDICT_INVALID" },
		"refusal":        func(r *AdhocEffectReceipt) { r.Refusal = " " },
		"reference":      func(r *AdhocEffectReceipt) { r.ReferenceID = "other" },
	} {
		t.Run(name, func(t *testing.T) {
			p, r := publicationFixture(t, true)
			mutate(&r.Receipt)
			_, err := DecodeAdhocEffectResult(publicationJSON(t, r), p)
			expectReferenceKind(t, err, "adhoc_reference_reused")
		})
	}
}

func TestArtifactEscalationSelector(t *testing.T) {
	p, _ := publicationFixture(t, true)
	op := p.Operation
	if _, err := DecodeAdhocOperationCommand(op); err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{"null", "2", "-1", `"1"`} {
		raw := strings.Replace(string(op.Command), `"artifact_escalation_version":1`, `"artifact_escalation_version":`+v, 1)
		if _, err := DecodeTaskAdhocCommand([]byte(raw)); err == nil {
			t.Fatalf("accepted %s", v)
		}
	}
	for _, mutate := range []func(*AdhocEffectOperation){
		func(op *AdhocEffectOperation) { op.Kind = "gate" },
		func(op *AdhocEffectOperation) { op.Run.RunID = "other" },
		func(op *AdhocEffectOperation) { op.OperationID = "other" },
		func(op *AdhocEffectOperation) { op.LeaseGeneration = "2" },
		func(op *AdhocEffectOperation) { op.Scope.TaskRef = "other" },
		func(op *AdhocEffectOperation) { op.Run.Attempt++ },
		func(op *AdhocEffectOperation) { op.Run.Placement = "pool" },
	} {
		bad := op
		mutate(&bad)
		if _, err := DecodeAdhocOperationCommand(bad); err == nil {
			t.Fatal("accepted mismatched operation")
		}
	}
	c, err := DecodeAdhocOperationCommand(op)
	if err != nil {
		t.Fatal(err)
	}
	for _, phase := range []string{"read", "prepare"} {
		c.Artifact.Phase = phase
		executor.SealArtifactRequest(c.Artifact)
		if _, err := DecodeTaskAdhocCommand(publicationJSON(t, c)); err == nil {
			t.Fatal("selected " + phase)
		}
	}
}
