package service

import (
	"context"
	"errors"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/plugins/weft-local/internal/designapproval"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

const implementationInstruction = "Design is complete and approved. This is the implementation stage. Implement the approved design in the Stage input block below. Ignore earlier directions to write, revise or review the six design artifacts or to stop after design, including those in the task description and design history. Follow the task's scope, acceptance criteria and delivery rules."

// implementationInput uses the placement's fenced transaction for both the
// current row and its approval evidence. Only prepare can report absence.
func (s ArtifactHookService) implementationInput(ctx context.Context, r executor.ArtifactRequest, a executor.ArtifactAck) (executor.ArtifactAck, error) {
	fail := func(reason string, err error) (executor.ArtifactAck, error) {
		return a, executor.ArtifactFailure(reason, err)
	}
	prepare := r.Phase == "prepare"
	if r.Binding.Stage != "in_progress" || s.proof != nil || len(r.Files)+len(r.Inputs)+len(r.Outputs)+len(r.Hook.Params) != 0 ||
		(!prepare && r.Phase != "read") || prepare != (r.StoredRef == "") || prepare != (r.ExpectedRevision == "") {
		return fail("ARTIFACT_BINDING_INVALID", nil)
	}
	id := r.Binding.TaskRef
	ports := designapproval.PortsFromStore(s.Store)
	d, err := s.Store.GetDesignByTaskID(ctx, id)
	if errors.Is(err, model.ErrNotFound) && prepare {
		if _, err := designapproval.EvaluateRequired(ctx, s.Store, ports, id); err != nil {
			return fail("ARTIFACT_READ_FAILED", err)
		}
		a.Receipt = executor.StageInputAbsent
		return a, nil
	}
	if err != nil || d == nil {
		return fail("ARTIFACT_READ_FAILED", err)
	}
	if d.TaskID != id || d.Status != string(model.DesignStatusApproved) {
		return fail("ARTIFACT_REVISION_CONFLICT", nil)
	}
	approval, err := designapproval.ResolveDesign(ctx, ports, d)
	if err != nil {
		return fail("ARTIFACT_READ_FAILED", err)
	}
	if !approval.ApprovalValid {
		return fail("ARTIFACT_REVISION_CONFLICT", nil)
	}
	a.StoredRef = d.ID
	a.Revision = designArtifactRevision(d)
	if !prepare && (a.StoredRef != r.StoredRef || a.Revision != r.ExpectedRevision) {
		return fail("ARTIFACT_REVISION_CONFLICT", nil)
	}
	body, err := executor.StageInputFile("body", d.Content)
	if err != nil {
		return a, err
	}
	a.Receipt = body.Digest
	if !prepare {
		instruction, err := executor.StageInputFile("instruction", implementationInstruction)
		if err != nil {
			return a, err
		}
		a.Files = []executor.ArtifactFile{instruction, body}
	}
	return a, nil
}
