package taskcoord

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/process"
)

func TestArtifactEscalationConfirmation(t *testing.T) {
	for _, mode := range []string{"confirmed", "conflict", "legacy"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			a, _ := transportFixture(t)
			var issued daemonproto.AdhocEffectParams
			selected := false
			a.Call = func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
				if method == daemonproto.MethodArtifactHookContract {
					c := daemonproto.ArtifactHookContract{Version: 1, Supported: true, Handlers: []string{"opaque"}}
					if mode != "legacy" {
						c.Extensions = []string{"adhoc-artifact-escalation-v1"}
					}
					return json.Marshal(c)
				}
				p, err := daemonproto.DecodeAdhocEffectRequest(method, raw)
				if err != nil {
					return nil, err
				}
				if _, err = daemonproto.AuthenticateAdhocEffectReference(p, daemonproto.AdhocEffectTrust{Scope: a.Scope, Keys: a.Bootstrap.Keys}); err != nil {
					return nil, err
				}
				phase := "active"
				if p.Operation.Kind == "reserve" {
					phase = "reserved"
				}
				r, err := daemonproto.NewAdhocEffectReceipt(p, phase, "")
				if err != nil {
					return nil, err
				}
				historical := method == daemonproto.MethodTaskAdhocInspect
				encode := func() ([]byte, error) {
					return json.Marshal(daemonproto.AdhocEffectResult{Version: 2, Receipt: r, Historical: historical})
				}
				if p.Operation.Kind == "artifact" {
					issued = p
					command, e := daemonproto.DecodeAdhocOperationCommand(p.Operation)
					if e != nil {
						return nil, e
					}
					selected = command.ArtifactEscalationVersion == 1
					r.Phase, r.Refusal, r.ArtifactReason = "refused", "review stopped", "ARTIFACT_HOOK_FAILED"
					if selected {
						if mode == "conflict" {
							prior, e := encode()
							if e != nil {
								return nil, e
							}
							if e = a.Authority.ResolveTaskEffect(ctx, a.Grant, p, prior); e != nil {
								return nil, e
							}
						}
						r.Event = &executor.EscalationEvent{TaskID: a.Grant.TaskRef, Reason: executor.EscalationReasonHumanReviewRequest, Question: "private-question", Options: []string{"private-option"}, Metadata: map[string]string{"review_session_id": "review-42"}}
					}
				}
				return encode()
			}
			reserve, err := a.Request("reserve", struct{}{})
			if err != nil {
				t.Fatal(err)
			}
			if _, err = a.Execute(ctx, reserve); err != nil {
				t.Fatal(err)
			}
			if err = a.Activate(ctx); err != nil {
				t.Fatal(err)
			}
			run, task, actor := a.Acquisition()
			req := executor.ArtifactRequest{Version: 1, Phase: "publish", Hook: process.ArtifactHook{Version: 1, Handler: "opaque"}, Binding: executor.ArtifactBinding{Actor: actor, TaskRef: task, RunID: run.RunID, Attempt: run.Attempt, Generation: run.Lease.Generation, Stage: "work", Visit: 1, WorkflowDigest: "sha"}}
			executor.SealArtifactRequest(&req)
			h := ArtifactHooks{Adapter: a, Declared: func(context.Context) error { return nil }}
			_, err = h.Invoke(ctx, req)
			if selected != (mode != "legacy") || issued.Operation.OperationID != req.OperationKey {
				t.Fatalf("selection=%v err=%v", selected, err)
			}
			var recovery *executor.ArtifactRecoveryError
			if mode == "conflict" {
				var request *executor.ArtifactReviewRequest
				var hold *TaskBindingRecoveryError
				if !errors.As(err, &recovery) || !errors.As(err, &hold) || errors.As(err, &request) {
					t.Fatalf("journal conflict must hold: %v", err)
				}
				return
			}
			var failed *executor.ArtifactError
			if !errors.As(err, &failed) || failed.Reason != "ARTIFACT_HOOK_FAILED" || strings.Contains(err.Error(), "private-") {
				t.Fatalf("bad refusal: %v", err)
			}
			var review *executor.ArtifactReviewRequest
			if errors.As(err, &review) != selected {
				t.Fatal("incorrect request type")
			}
			if selected && failed.Err.Error() != "artifact review requires a human decision" {
				t.Fatal("unexpected public error")
			}
			for range 2 {
				receipt, e := a.Inspect(ctx, issued)
				if e != nil || (receipt.Event != nil) != selected {
					t.Fatalf("historical inspection: %v", e)
				}
			}
		})
	}
}
