package conformancetest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/process"
)

func taskAdhocWireFixture(t *testing.T) daemonproto.TaskAdhocParams {
	t.Helper()
	run := executor.RunBinding{RunID: "run", Attempt: 1, Placement: "adhoc", DispatchedAt: time.Now().UTC(), Lease: executor.LeaseRef{Token: "private-token", Generation: "1"}}
	intent := daemonproto.TaskAdhocIntent{Version: 1, BindingID: "binding", ReservationID: "reservation", ActorID: "actor", StoreID: "store", Command: json.RawMessage(`{}`)}
	intent.Authority = daemonproto.TaskAdhocAuthority{AuthorityID: "authority", Run: run, OwnerID: "owner", SourceRoot: t.TempDir(), TaskRef: "opaque-subject", TTLNS: int64(time.Minute), CadenceNS: int64(time.Second)}
	return daemonproto.TaskAdhocParams{Intent: intent, Operation: daemonproto.TaskAdhocOperation{ID: "operation", Kind: "artifact", Digest: strings.Repeat("a", 64)}}
}
func artifactWireContract(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	for _, raw := range []string{`null`, `{}`, `{"version":2,"supported":true,"handlers":["opaque"]}`, `{"version":1,"supported":true,"handlers":["opaque"],"extra":true}`} {
		if _, err := daemonproto.DecodeArtifactHookContract([]byte(raw)); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
	r := executor.ArtifactRequest{Version: 1, Phase: "prepare", Hook: process.ArtifactHook{Version: 1, Handler: "opaque"}, Binding: executor.ArtifactBinding{Actor: "executing-agent", TaskRef: "task", RunID: "run", Attempt: 1, Generation: "generation", Stage: "alpha", Visit: 1, WorkflowDigest: "sha"}}
	executor.SealArtifactRequest(&r)
	raw, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = daemonproto.DecodeArtifactRequest(raw); err != nil {
		t.Fatal(err)
	}
	mutated := strings.Replace(string(raw), "executing-agent", "coordinator", 1)
	if _, err := daemonproto.DecodeArtifactRequest([]byte(mutated)); err == nil {
		t.Fatal("accepted mutated actor with original digest")
	}
	if _, err := daemonproto.DecodeArtifactRequest([]byte(`{"version":1,"version":1}`)); err == nil {
		t.Fatal("duplicate key accepted")
	}
}

func artifactStageExtensions(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	required := daemonproto.ArtifactDistinctActorExtensions()
	decode := func(c daemonproto.ArtifactHookContract) (daemonproto.ArtifactHookContract, error) {
		t.Helper()
		raw, err := json.Marshal(c)
		if err != nil {
			t.Fatal(err)
		}
		return daemonproto.DecodeArtifactHookContract(raw)
	}
	satisfied := func(contract daemonproto.ArtifactHookContract) bool {
		return len(daemonproto.MissingDistinctActorExtensions(contract)) == 0
	}
	complete := daemonproto.ArtifactHookContract{Version: 1, Supported: true, Handlers: []string{"opaque"}, Extensions: append([]string{}, required...)}
	contract, err := decode(complete)
	if err != nil || !satisfied(contract) {
		t.Fatal(contract, err)
	}
	for i := range required {
		partial := complete
		partial.Extensions = append(append([]string{}, required[:i]...), required[i+1:]...)
		decoded, err := decode(partial)
		if err != nil {
			t.Fatal(err)
		}
		if satisfied(decoded) {
			t.Fatalf("contract missing %s was accepted", required[i])
		}
	}
	r := executor.ArtifactRequest{Version: 1, Phase: "publish", Hook: process.ArtifactHook{Version: 1, Handler: "opaque"}, Binding: executor.ArtifactBinding{Actor: "spawned", TaskRef: "task", RunID: "run", Attempt: 1, Generation: "generation", Stage: "inspect", Visit: 2, WorkflowDigest: "sha"}, Inputs: []executor.ArtifactInput{{StoredRef: "ref", Revision: "revision", Receipt: "receipt", Binding: executor.ArtifactBinding{Actor: "author"}}}}
	executor.SealArtifactRequest(&r)
	raw, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = daemonproto.DecodeArtifactRequest(raw); err != nil {
		t.Fatal(err)
	}
	for _, mutated := range []string{strings.Replace(string(raw), `"revision":"revision"`, `"revision":"earlier"`, 1), strings.Replace(string(raw), `"receipt":"receipt"`, `"reviewer_id":"author","receipt":"receipt"`, 1)} {
		if _, err := daemonproto.DecodeArtifactRequest([]byte(mutated)); err == nil {
			t.Fatal("forged or unknown nested input accepted")
		}
	}
}

func artifactFeedbackNegotiation(t *testing.T) {
	for version, name := range []string{"legacy", "typed", "identified"} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
			p := taskAdhocWireFixture(t)
			r := executor.ArtifactRequest{Version: 1, Phase: "publish", Hook: process.ArtifactHook{Version: 1, Handler: "opaque"}, Binding: executor.ArtifactBinding{Actor: "actor", TaskRef: p.Intent.Authority.TaskRef, RunID: "run", Attempt: 1, Generation: "1", Stage: "alpha", Visit: 1, WorkflowDigest: "sha"}}
			executor.SealArtifactRequest(&r)
			command := daemonproto.TaskAdhocCommand{Artifact: &r, ArtifactFeedbackVersion: version}
			raw, err := json.Marshal(command)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := daemonproto.DecodeTaskAdhocCommand(raw); err != nil {
				t.Fatal(err)
			}
			p.Intent.Command = raw
			p.Operation.Kind = "artifact"
			ack := executor.ArtifactAck{Version: 1, Phase: r.Phase, Binding: r.Binding, OperationKey: r.OperationKey, InputDigest: r.InputDigest, StoredRef: "stored", Revision: "rev", Receipt: "receipt", Review: "revision_required", LifecycleAcknowledged: true, LifecycleSatisfied: true, Feedback: []string{"repair"}}
			if version > 0 {
				ack.Findings = []executor.ArtifactFinding{{Severity: "MEDIUM", Message: "repair"}}
			}
			if version == daemonproto.ArtifactFeedbackIdentityVersion {
				ack.Findings[0].RuleID, ack.Findings[0].TargetAnchor = "missing-proof", "AC9"
			}
			receipt := daemonproto.TaskAdhocReceipt{Version: 1, OperationID: p.Operation.ID, BindingID: p.Intent.BindingID, ReservationID: p.Intent.ReservationID, TaskRef: p.Intent.Authority.TaskRef, ActorID: p.Intent.ActorID, StoreID: p.Intent.StoreID, Run: p.Intent.Authority.Run, Kind: "artifact", Digest: p.Operation.Digest, Phase: "active", Artifact: &ack}
			encoded, err := json.Marshal(receipt)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := daemonproto.DecodeArchivedTaskAdhocReceipt(encoded, p); err != nil {
				t.Fatal(err)
			}
			if version == 0 {
				ack.Findings = []executor.ArtifactFinding{{Severity: "MEDIUM", Message: "repair"}}
			} else if version == 1 {
				ack.Findings[0].TargetAnchor = "unexpected"
			} else {
				ack.Findings = nil
			}
			encoded, err = json.Marshal(receipt)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := daemonproto.DecodeArchivedTaskAdhocReceipt(encoded, p); err == nil {
				t.Fatal("feedback not bound to negotiated shape")
			}
		})
	}
	t.Run("invalid-command", func(t *testing.T) {
		t.Setenv("HOME", t.TempDir())
		t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
		for _, raw := range []string{`{"artifact_feedback_version":1}`, `{"artifact_feedback_version":3}`, `{"unknown":true}`} {
			if _, err := daemonproto.DecodeTaskAdhocCommand(json.RawMessage(raw)); err == nil {
				t.Fatalf("invalid option accepted: %s", raw)
			}
		}
	})
}

// RunArtifactHooks checks artifact wire codecs and the selected provider's
// negotiation response. Host binding and storage policy stay in host tests.
func RunArtifactHooks(t *testing.T, invoke func(context.Context, string, json.RawMessage) (json.RawMessage, error)) {
	t.Helper()
	if invoke == nil {
		t.Fatal("missing artifact provider")
	}
	t.Run("artifact-wire", artifactWireContract)
	t.Run("artifact-stage-inputs", artifactStageExtensions)
	t.Run("artifact-feedback", artifactFeedbackNegotiation)
	t.Run("artifact-provider-contract", func(t *testing.T) {
		raw, err := invoke(t.Context(), daemonproto.MethodArtifactHookContract, json.RawMessage(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		contract, err := daemonproto.DecodeArtifactHookContract(raw)
		if err != nil {
			t.Fatal(err)
		}
		if missing := daemonproto.MissingDistinctActorExtensions(contract); len(missing) != 0 {
			t.Fatalf("provider contract missing required distinct-actor extensions: %v", missing)
		}
	})
}

// RunArtifactPrepareConflict exercises the actual provider hook. The fixture
// supplies an authenticated operation against a protected stored artifact.
func RunArtifactPrepareConflict(t *testing.T, hooks executor.ArtifactHooks, request executor.ArtifactRequest, owner, remedy string) {
	t.Helper()
	if !executor.ArtifactHooksAvailable(hooks) || request.Phase != "prepare" || owner == "" || remedy == "" {
		t.Fatal("expected protected prepare fixture with owner and remedy")
	}
	if err := checkPrepareConflict(t.Context(), hooks, request, owner, remedy); err != nil {
		t.Fatal(err)
	}
}

func checkPrepareConflict(ctx context.Context, hooks executor.ArtifactHooks, request executor.ArtifactRequest, owner, remedy string) error {
	_, err := hooks.Invoke(ctx, request)
	var conflict *executor.ArtifactError
	if !errors.As(err, &conflict) || conflict == nil || conflict.Reason != "ARTIFACT_REVISION_CONFLICT" || !strings.Contains(err.Error(), owner) || !strings.Contains(err.Error(), remedy) {
		return fmt.Errorf("prepare must refuse before execution with revision conflict naming %q and %q, got %v", owner, remedy, err)
	}
	return nil
}

// RunArtifactPrepareAllowed checks the positive control for a protected artifact.
// The provider supplies a separately authenticated request for its current owner.
func RunArtifactPrepareAllowed(t *testing.T, hooks executor.ArtifactHooks, request executor.ArtifactRequest, ref, revision string) {
	t.Helper()
	if !executor.ArtifactHooksAvailable(hooks) || request.Phase != "prepare" || ref == "" || revision == "" {
		t.Fatal("expected eligible prepare fixture with a stored revision")
	}
	ack, err := hooks.Invoke(t.Context(), request)
	if err != nil {
		t.Fatalf("eligible prepare refused: %v", err)
	}
	if err := executor.ValidateArtifactAck(request, ack); err != nil {
		t.Fatalf("eligible prepare acknowledgment: %v", err)
	}
	if ack.StoredRef != ref || ack.Revision != revision {
		t.Fatal("eligible prepare did not return the current stored revision")
	}
}
