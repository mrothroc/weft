package embeddedstorage

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	coregate "wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/plugins/weft-local/internal/gates"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/releasecode"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// UpdateReleaseWithDeferrals commits one in_progress→deployed release
// transition together with its audit rows. It is the shared local transaction
// for both update envelopes:
//
//   - an explicit deferral update writes one release_code_review_deferrals row
//     per accepted deferral; and
//   - a version 2 (per-reviewer) pass writes exactly one
//     release_review_decisions row.
//
// Both writes ride in the same transaction as the release status change, so a
// failed status write leaves no audit and a failed audit leaves the release
// undeployed. The name is retained for the existing wiring; the function is the
// atomic deploy writer, not only the deferral path.
func UpdateReleaseWithDeferrals(ctx context.Context, store storage.Store, id string, update model.UpdateRelease, intent service.ReleaseTransitionIntent) (*model.Release, error) {
	if len(intent.Deferrals) != 0 {
		if err := intent.ValidateDeferralUpdate(update); err != nil {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: err.Error()}
		}
	} else if update.Status == nil || *update.Status != string(model.ReleaseStatusDeployed) {
		return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: "the atomic release transition requires an in_progress to deployed update"}
	}
	intent.Operator = strings.TrimSpace(intent.Operator)
	var release *model.Release
	var result coregate.RunResult
	var drafts []releasecode.DeferralAuditDraft
	var decision *releasecode.ReleaseReviewDecision
	var recordedAt time.Time
	err := store.WithTx(ctx, func(tx storage.Store) error {
		current, err := tx.GetRelease(ctx, id)
		if err != nil {
			return mapStoreError(err, "release")
		}
		if current.Status != string(model.ReleaseStatusInProgress) {
			return &ProtocolError{Code: "INVALID_PARAMS", Message: "the atomic release transition requires an in_progress release; read the current release status"}
		}
		if update.ExpectedUpdatedAt != nil && !current.UpdatedAt.Equal(*update.ExpectedUpdatedAt) {
			return fmt.Errorf("release %s changed before evaluating deferrals: %w", id, model.ErrConflict)
		}
		var output coregate.StageOutput
		result, output, err = evaluateReleaseTransition(ctx, tx, current.ID, current.Status, *update.Status, intent)
		if err != nil {
			return err
		}
		input, ok := output.Data.(gates.ReleaseDeployInput)
		if !ok {
			return fmt.Errorf("release_shipped did not return deploy evidence")
		}
		drafts, err = acceptedDeferralDrafts(result, input, intent)
		if err != nil {
			return err
		}
		decision, err = acceptedReleaseReviewDecision(result, input, intent.Operator)
		if err != nil {
			return err
		}
		recordedAt = time.Now().UTC()
		if len(drafts) != 0 {
			writer, ok := tx.(storage.ReleaseCodeDeferralAuditWriter)
			if !ok {
				return fmt.Errorf("transaction does not support writing the deferral audit")
			}
			if err := writer.AppendReleaseCodeDeferralAudits(ctx, drafts, recordedAt); err != nil {
				return err
			}
		}
		if decision != nil {
			writer, ok := tx.(storage.ReleaseReviewDecisionWriter)
			if !ok {
				return fmt.Errorf("transaction does not support writing the release review decision")
			}
			if err := writer.AppendReleaseReviewDecision(ctx, *decision, recordedAt); err != nil {
				return err
			}
		}
		update.ExpectedUpdatedAt = &current.UpdatedAt
		release, err = tx.UpdateRelease(ctx, current.ID, update)
		if err != nil {
			return fmt.Errorf("update release status after deferral audit: %w", err)
		}
		deploy := input.CodeReview
		head, err := releasecode.Head(ctx, deploy.DeployRoot)
		if err != nil {
			return fmt.Errorf("recheck deploy commit before commit: %w", err)
		}
		if head != deploy.DeployCommit {
			return fmt.Errorf("deploy checkout HEAD changed; review the current commit before retrying")
		}
		return nil
	})
	if err != nil {
		var protocol *ProtocolError
		if errors.As(err, &protocol) {
			return nil, err
		}
		return nil, &ProtocolError{Code: "GATE_FAILED", Message: fmt.Sprintf("could not commit the release review audit and release transition: %v; resolve the failure and retry from the target checkout", err)}
	}

	logReleaseTransitionAdvisories(ctx, id, string(model.ReleaseStatusInProgress), string(model.ReleaseStatusDeployed), result)
	for _, draft := range drafts {
		slog.InfoContext(ctx, "release code-review deferral recorded",
			"audit", true, "release_id", id, "review_result_id", draft.ReviewResultID, "review_attempt_id", draft.ReviewAttemptID,
			"finding_id", draft.Finding, "task_id", draft.TaskID, "named_test", draft.NamedTest,
			"operator", draft.Operator, "reason", draft.Reason, "deploy_commit", draft.DeployCommit, "recorded_at", recordedAt)
	}
	if decision != nil {
		slog.InfoContext(ctx, "release review decision recorded",
			"audit", true, "release_id", id, "outcome", decision.Outcome, "head_commit", decision.HeadCommit,
			"policy_sha256", decision.PolicySHA256, "selected_result_ids", decision.SelectedResultIDs,
			"operator", decision.Operator, "bypass_reason", decision.BypassReason, "recorded_at", recordedAt)
	}
	return release, nil
}

// acceptedDeferralDrafts binds every deferral the gate accepted back to the
// exact deploy evidence the gate saw. Version 2 drafts carry their reviewer
// row's attempt and result; version 1 drafts carry the single latest row. A
// deferral that names a different reviewer's finding is rejected here because
// the gate only ever emits a draft bound to the row that owns that finding.
func acceptedDeferralDrafts(result coregate.RunResult, input gates.ReleaseDeployInput, intent service.ReleaseTransitionIntent) ([]releasecode.DeferralAuditDraft, error) {
	if len(intent.Deferrals) == 0 {
		return nil, nil
	}
	ev := input.CodeReview
	requested := make(map[string]releasecode.Deferral, len(intent.Deferrals))
	for _, deferral := range intent.Deferrals {
		requested[deferral.Finding] = deferral
	}

	var v1Evidence releasecode.Evidence
	var v1Err error
	if !ev.HasAttempts {
		v1Evidence, v1Err = releasecode.Decode(ev.LatestEvidenceJSON)
		if v1Err != nil {
			return nil, fmt.Errorf("decode the accepted review binding: %w", v1Err)
		}
	}

	var drafts []releasecode.DeferralAuditDraft
	for _, annotation := range result.Annotations {
		draft, ok := annotation.(releasecode.DeferralAuditDraft)
		if !ok {
			continue
		}
		if draft.Deferral != requested[draft.Finding] || draft.ReleaseID != input.ReleaseID ||
			draft.Operator != intent.Operator || draft.DeployCommit != ev.DeployCommit {
			return nil, fmt.Errorf("release_shipped returned a deferral audit inconsistent with the deploy evidence")
		}
		if ev.HasAttempts {
			attempt, ok := v2AttemptForResult(ev, draft.ReviewResultID)
			if !ok || attempt.AttemptID != draft.ReviewAttemptID {
				return nil, fmt.Errorf("release_shipped returned a deferral audit that does not bind to the accepted per-reviewer attempt")
			}
		} else if draft.ReviewResultID != ev.LatestReviewID || draft.ReviewAttemptID != v1Evidence.AttemptID {
			return nil, fmt.Errorf("release_shipped returned a deferral audit inconsistent with the deploy evidence")
		}
		delete(requested, draft.Finding)
		drafts = append(drafts, draft)
	}
	if len(requested) != 0 || len(drafts) != len(intent.Deferrals) {
		return nil, fmt.Errorf("release_shipped did not approve every requested deferral for audit")
	}
	return drafts, nil
}

// v2AttemptForResult returns the finalized per-reviewer attempt that owns the
// given result id.
func v2AttemptForResult(ev gates.CodeReviewEvidence, resultID string) (model.ReleaseReviewAttempt, bool) {
	for _, attempt := range ev.Attempts {
		if attempt.ResultID == resultID {
			return attempt, true
		}
	}
	return model.ReleaseReviewAttempt{}, false
}

// acceptedReleaseReviewDecision extracts the single accepted version 2
// deploy decision from the gate annotations. A version 1 pass must not carry
// one (that would change the retained behavior); a version 2 pass must carry
// exactly one, so a missing or duplicated draft refuses and rolls the
// transaction back.
func acceptedReleaseReviewDecision(result coregate.RunResult, input gates.ReleaseDeployInput, operator string) (*releasecode.ReleaseReviewDecision, error) {
	var draft *releasecode.ReleaseReviewDecisionDraft
	for _, annotation := range result.Annotations {
		value, ok := annotation.(releasecode.ReleaseReviewDecisionDraft)
		if !ok {
			continue
		}
		if draft != nil {
			return nil, fmt.Errorf("release_shipped returned more than one release review decision")
		}
		copied := value
		draft = &copied
	}
	if !input.CodeReview.HasAttempts {
		if draft != nil {
			return nil, fmt.Errorf("a version 1 deploy must not record a release review decision")
		}
		return nil, nil
	}
	if draft == nil {
		return nil, fmt.Errorf("the version 2 deploy pass did not return a release review decision")
	}
	if draft.ReleaseID != input.ReleaseID || draft.HeadCommit != input.CodeReview.DeployCommit {
		return nil, fmt.Errorf("release_shipped returned a release review decision that does not match the deploy scope")
	}
	return &releasecode.ReleaseReviewDecision{
		ReleaseID:         draft.ReleaseID,
		Target:            draft.Target,
		HeadCommit:        draft.HeadCommit,
		PolicySHA256:      draft.PolicySHA256,
		SelectedResultIDs: draft.SelectedResultIDs,
		Outcome:           draft.Outcome,
		Reasons:           draft.Reasons,
		Operator:          operator,
		BypassReason:      draft.BypassReason,
	}, nil
}
