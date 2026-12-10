package runcomposition

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"testing"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/process"
)

type stagePolicyHooks struct{ calls int }

func (*stagePolicyHooks) Contract(context.Context) error { return nil }
func (h *stagePolicyHooks) Invoke(_ context.Context, r executor.ArtifactRequest) (executor.ArtifactAck, error) {
	h.calls++
	content := []byte("stored exact revision")
	digest := sha256.Sum256(content)
	return executor.ArtifactAck{Version: 1, Phase: r.Phase, Binding: r.Binding, OperationKey: r.OperationKey, InputDigest: r.InputDigest, StoredRef: r.StoredRef, Revision: r.ExpectedRevision, Files: []executor.ArtifactFile{{Name: "opaque", Content: content, Digest: hex.EncodeToString(digest[:])}}}, nil
}
func TestApprovedStageCapabilitySelection(t *testing.T) {
	for _, review := range []string{"approved", "pending", "unobserved"} {
		t.Run(review, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
			h := &stagePolicyHooks{}
			state := process.State{ArtifactHook: &process.ArtifactHook{Version: 1, Handler: "inspect", Params: map[string]string{"execution.source_stage": "compose", "execution.requires_capability": "opaque:independent", "execution.approved_passthrough": "true"}}}
			source := executor.ArtifactStageOutput{Hook: process.ArtifactHook{Version: 1, Handler: "store"}, Receipt: executor.ArtifactAck{StoredRef: "stored", Revision: "revision", Receipt: "receipt", Review: review, Binding: executor.ArtifactBinding{Actor: "author"}, LifecycleAcknowledged: true, LifecycleSatisfied: true}}
			if review == "unobserved" {
				source.Receipt.Review = "approved"
			}
			raw, err := json.Marshal(struct{ Data executor.ArtifactStageOutput }{source})
			if err != nil {
				t.Fatal(err)
			}
			record := executor.RunState{Context: executor.RunStateContext{AuthorRef: "author"}, StageVisits: []executor.RunStateVisit{{Stage: "compose", Status: "complete", Output: executor.RunStateArtifact{Content: string(raw)}}}}
			policy := ArtifactStagePolicy{hooks: h, observer: emptyStageCapabilities{}, check: func(context.Context) error { return nil }}
			if review == "unobserved" {
				policy.observer = nil
			}
			plan, err := policy.PlanArtifactStage(t.Context(), state, executor.ArtifactBinding{Actor: "author"}, record)
			if review == "pending" || review == "unobserved" {
				if err == nil {
					t.Fatal("pending or unobserved owner self-approved the stage")
				}
				return
			}
			if err != nil || plan.Mode != "satisfied" || h.calls != 1 || len(plan.Inputs) != 1 || len(plan.Files) != 1 {
				t.Fatalf("approved owner receipt not satisfied: %+v %v reads=%d", plan, err, h.calls)
			}
			if plan.Receipt.Binding.Actor != "author" {
				t.Fatal("satisfaction invented a reviewer")
			}
		})
	}
}

type emptyStageCapabilities struct{}

func (emptyStageCapabilities) ObservePromptCapabilities(context.Context, []string) (map[string][]string, func(context.Context) error, error) {
	return map[string][]string{"daemon": {}}, func(context.Context) error { return nil }, nil
}
