package runcomposition

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/process"
	"wefthq.dev/weft/core/worker"
)

type ArtifactStagePolicy struct {
	hooks    executor.ArtifactHooks
	observer worker.PromptCapabilityObserver
	check    func(context.Context) error
}

func (c Capabilities) BindArtifactStagePolicy(h executor.ArtifactHooks, check func(context.Context) error) executor.ArtifactStagePlanner {
	observer, _ := c.Prompts.(worker.PromptCapabilityObserver)
	return ArtifactStagePolicy{h, observer, check}
}
func (p ArtifactStagePolicy) PlanArtifactStage(ctx context.Context, s process.State, b executor.ArtifactBinding, record executor.RunState) (executor.ArtifactStagePlan, error) {
	plan := executor.ArtifactStagePlan{Mode: "execute"}
	if s.ArtifactHook == nil || s.ArtifactHook.Params["execution.source_stage"] == "" {
		return plan, nil
	}
	fail := func(reason string) (executor.ArtifactStagePlan, error) {
		return plan, executor.ArtifactFailure(reason, nil)
	}
	if p.check == nil || p.observer == nil || p.hooks == nil {
		return fail("ARTIFACT_STAGE_POLICY_UNAVAILABLE")
	}
	if err := p.check(ctx); err != nil {
		return plan, err
	}
	source := s.ArtifactHook.Params["execution.source_stage"]
	var original executor.ArtifactStageOutput
	var content string
	for _, v := range record.StageVisits {
		if v.Stage == source && v.Status == "complete" {
			content = v.Output.Content
		}
	}
	if content == "" {
		for _, v := range record.ImportedOutputs {
			if v.State == source {
				content = v.Artifact.Content
			}
		}
	}
	var out struct{ Data executor.ArtifactStageOutput }
	if content == "" || json.Unmarshal([]byte(content), &out) != nil {
		return fail("ARTIFACT_BINDING_INVALID")
	}
	original = out.Data
	a := original.Receipt
	if a.StoredRef == "" || a.Revision == "" || a.Receipt == "" || a.Binding.Actor != record.Context.AuthorRef || !a.LifecycleSatisfied || !a.LifecycleAcknowledged {
		return fail("ARTIFACT_BINDING_INVALID")
	}
	hook := original.Hook
	if hook.Handler == "" {
		return fail("ARTIFACT_BINDING_INVALID")
	}
	r := executor.ArtifactRequest{Version: 1, Phase: "read", Hook: hook, Binding: b, StoredRef: a.StoredRef, ExpectedRevision: a.Revision}
	executor.SealArtifactRequest(&r)
	read, err := p.hooks.Invoke(ctx, r)
	if err != nil {
		return plan, err
	}
	if err = executor.ValidateArtifactAck(r, read); err != nil {
		return plan, err
	}
	if recovery := record.Recovery; recovery != nil && recovery.Stage == s.Name && a.StoredRef == recovery.StoredRef && a.Revision == recovery.Revision && read.Receipt != a.Receipt {
		return fail("ARTIFACT_REVISION_CONFLICT")
	}
	total := 0
	for _, f := range read.Files {
		sum := sha256.Sum256(f.Content)
		if f.Digest != hex.EncodeToString(sum[:]) {
			return fail("ARTIFACT_MALFORMED")
		}
		total += len(f.Content)
	}
	if total > executor.MaxArtifactBundleBytes {
		return fail("ARTIFACT_TOO_LARGE")
	}
	input := executor.ArtifactInput{Binding: a.Binding, Hook: hook, StoredRef: a.StoredRef, Revision: a.Revision, Receipt: a.Receipt}
	plan.Inputs = []executor.ArtifactInput{input}
	plan.Files = read.Files
	declared := false
	if p.observer != nil {
		caps, validate, e := p.observer.ObservePromptCapabilities(ctx, []string{"daemon"})
		if e != nil {
			return plan, e
		}
		if validate == nil {
			return fail("ARTIFACT_STAGE_POLICY_UNAVAILABLE")
		}
		if e = validate(ctx); e != nil {
			return plan, e
		}
		declared = slices.Contains(caps["daemon"], s.ArtifactHook.Params["execution.requires_capability"])
	}
	if !declared {
		if s.ArtifactHook.Params["execution.approved_passthrough"] != "true" || a.Review != "approved" {
			return fail("ARTIFACT_STAGE_POLICY_UNAVAILABLE")
		}
		plan.Mode = "satisfied"
		plan.Receipt = a
	}
	return plan, nil
}
