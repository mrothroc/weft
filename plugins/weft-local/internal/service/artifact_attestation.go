package service

import (
	"context"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/plugins/weft-local/internal/designapproval"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	pluginreview "wefthq.dev/weft/plugins/weft-local/internal/review"
)

type designVerdict struct {
	Version            int                    `json:"version"`
	StoredRef          string                 `json:"stored_ref"`
	Revision           string                 `json:"revision"`
	StructuralReviewID string                 `json:"structural_review_id"`
	Verdict            string                 `json:"verdict"`
	Findings           []pluginreview.Finding `json:"findings"`
}

func (s ArtifactHookService) attestDesign(ctx context.Context, r executor.ArtifactRequest, actor string) (executor.ArtifactAck, error) {
	a := executor.ArtifactAck{Version: 1, Phase: r.Phase, Binding: r.Binding, OperationKey: r.OperationKey, InputDigest: r.InputDigest}
	fail := func(reason string, err error) (executor.ArtifactAck, error) {
		return a, executor.ArtifactFailure(reason, err)
	}
	if s.proof == nil || s.proof.actor != actor || s.proof.task != r.Binding.TaskRef || len(r.Inputs) != 1 {
		return fail("ARTIFACT_BINDING_INVALID", nil)
	}
	input := r.Inputs[0]
	d, err := s.Store.GetDesignByTaskID(ctx, r.Binding.TaskRef)
	if err != nil {
		return fail("ARTIFACT_HOOK_FAILED", err)
	}
	task, err := s.Store.GetTask(ctx, r.Binding.TaskRef)
	if err != nil {
		return fail("ARTIFACT_HOOK_FAILED", err)
	}
	if err = designapproval.RequireIndependence(actor, d.Author, task.ClaimedBy); err != nil {
		return fail("ARTIFACT_IDENTITY_MISMATCH", err)
	}
	a.StoredRef = d.ID
	a.Revision = designArtifactRevision(d)
	if input.StoredRef != d.ID || input.Revision != a.Revision || input.Binding.Actor != d.Author || r.ExpectedRevision != a.Revision {
		return fail("ARTIFACT_REVISION_CONFLICT", nil)
	}
	if r.Phase == "prepare" {
		return a, nil
	}
	if r.Phase != "publish" || len(r.Files) != 1 || r.Files[0].Name != "design_verdict" {
		return fail("ARTIFACT_VERDICT_INVALID", nil)
	}
	var verdict designVerdict
	if err = jsonstrict.Decode(r.Files[0].Content, &verdict); err != nil {
		return fail("ARTIFACT_VERDICT_INVALID", err)
	}
	if verdict.Version != 1 || verdict.Findings == nil || verdict.StoredRef != input.StoredRef || verdict.Revision != input.Revision || verdict.StructuralReviewID != input.Receipt {
		return fail("ARTIFACT_VERDICT_INVALID", nil)
	}
	command, err := normalizeAttestationCommand(DesignAttestationCommand{TaskID: task.ID, StructuralReviewID: verdict.StructuralReviewID, ReviewerID: actor, ReviewerKind: "agent", Verdict: verdict.Verdict, Findings: verdict.Findings})
	if err != nil {
		return fail("ARTIFACT_VERDICT_INVALID", err)
	}
	result, err := (&DesignAttestationService{tasks: s.Tasks}).attestInTransaction(ctx, s.Store, command, s.proof)
	if err != nil {
		return fail("ARTIFACT_LIFECYCLE_REFUSED", err)
	}
	// Read back the committed-in-transaction state; command intent is not an ack.
	saved, err := s.Store.GetDesign(ctx, d.ID)
	if err != nil {
		return fail("ARTIFACT_HOOK_FAILED", err)
	}
	current, err := s.Store.GetTask(ctx, task.ID)
	if err != nil {
		return fail("ARTIFACT_HOOK_FAILED", err)
	}
	a.Revision = designArtifactRevision(saved)
	a.Receipt = result.Attestation.ID
	a.LifecycleAcknowledged = true
	a.LifecycleSatisfied = true
	if verdict.Verdict == model.DesignAttestationApproved {
		resolved, e := designapproval.ResolveCurrent(ctx, designapproval.PortsFromStore(s.Store), task.ID)
		if e != nil || resolved.ApprovalSource != model.DesignApprovalAttestation || !resolved.SatisfiesReview() || current.Status != model.TaskStatusReadyForImplementation {
			return fail("ARTIFACT_LIFECYCLE_REFUSED", e)
		}
		a.Review = "approved"
	} else {
		if current.Status != model.TaskStatusNeedsDesign {
			return fail("ARTIFACT_LIFECYCLE_REFUSED", nil)
		}
		a.Review = "revision_required"
		a.NextState = r.Hook.Params["revision_target"]
		if a.NextState == "" {
			return fail("ARTIFACT_BINDING_INVALID", nil)
		}
		artifactFindings(&a, result.Attestation.Findings)
	}
	return a, nil
}
