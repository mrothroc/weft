package service

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/releasecode"
)

func normalizeCodeJudgment(cmd CodeAttestCommand) (CodeAttestCommand, error) {
	cmd.InputID = strings.TrimSpace(cmd.InputID)
	cmd.ReviewerID = strings.TrimSpace(cmd.ReviewerID)
	cmd.ReviewerKind = strings.TrimSpace(cmd.ReviewerKind)
	cmd.Model = strings.TrimSpace(cmd.Model)
	cmd.Disposition = strings.ToLower(strings.TrimSpace(cmd.Disposition))
	cmd.Summary = strings.TrimSpace(cmd.Summary)
	cmd.SubmittedBy = strings.TrimSpace(cmd.SubmittedBy)
	if cmd.InputID == "" {
		return cmd, codeAttestRefusal("input_id_required", "input_id is required", model.ErrInvalid)
	}
	if cmd.ReviewerID == "" {
		return cmd, codeAttestRefusal("reviewer_id_required", "reviewer_id is required", model.ErrInvalid)
	}
	if cmd.ReviewerKind != "agent" && cmd.ReviewerKind != "human" {
		return cmd, codeAttestRefusal("reviewer_kind_invalid", "reviewer_kind must be agent or human", model.ErrInvalid)
	}
	if (cmd.ReviewerKind == "agent") != (cmd.Model != "") {
		return cmd, codeAttestRefusal("reviewer_model_invalid", "only agents must supply a model", model.ErrInvalid)
	}
	switch cmd.Disposition {
	case releasecode.DispositionApproved, releasecode.DispositionNeedsRevision, releasecode.DispositionRejected:
	default:
		return cmd, codeAttestRefusal("disposition_invalid", "disposition must be approved, needs_revision or rejected", model.ErrInvalid)
	}
	if cmd.Summary == "" {
		return cmd, codeAttestRefusal("summary_required", "summary is required", model.ErrInvalid)
	}
	if cmd.Disposition == releasecode.DispositionNeedsRevision && len(cmd.Findings) == 0 {
		return cmd, codeAttestRefusal("findings_required", "needs_revision requires at least one finding", model.ErrInvalid)
	}

	return cmd, nil
}

// Release attempts persist a separate digest, even when empty. Task requests
// use the immutable evidence bytes themselves as the source of truth.
func checkCodeInput(request []byte, inputID string, stored *string) error {
	if len(request) == 0 {
		return codeAttestRefusal("pending_scope_unknown", "the pending attestation has no stored request; its scope cannot be established", model.ErrConflict)
	}
	if stored != nil && *stored != inputID {
		return codeAttestRefusal("input_id_mismatch", fmt.Sprintf("pending attestation is bound to input %q, not %q", *stored, inputID), model.ErrConflict)
	}
	sum := sha256.Sum256(request)
	if hex.EncodeToString(sum[:]) != inputID {
		return codeAttestRefusal("stored_request_digest_mismatch", "the pending attestation's stored request does not hash to the submitted input id", model.ErrConflict)
	}

	return nil
}

func sameReviewer(a, b string) bool {
	return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b))
}

func checkCodeIndependence(cmd CodeAttestCommand, tasks []model.Task) error {
	for _, task := range tasks {
		if sameReviewer(task.ClaimedBy, cmd.ReviewerID) {
			return codeAttestRefusal("reviewer_is_claimant", fmt.Sprintf("reviewer %q claimed release task %s", cmd.ReviewerID, task.ID), model.ErrForbidden)
		}
	}
	if cmd.Model != "" && slices.Contains(cmd.Policy.ImplementerModels, cmd.Model) {
		return codeAttestRefusal("implementer_model", fmt.Sprintf("reviewer model %q is a declared implementer model", cmd.Model), model.ErrForbidden)
	}

	return nil
}
