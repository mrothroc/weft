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

// UpdateReleaseWithDeferrals is the shared local transaction for both update envelopes.
func UpdateReleaseWithDeferrals(ctx context.Context, store storage.Store, id string, update model.UpdateRelease, intent service.ReleaseTransitionIntent) (*model.Release, error) {
	if err := intent.ValidateDeferralUpdate(update); err != nil {
		return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: err.Error()}
	}
	intent.Operator = strings.TrimSpace(intent.Operator)
	var release *model.Release
	var result coregate.RunResult
	var drafts []releasecode.DeferralAuditDraft
	var recordedAt time.Time
	err := store.WithTx(ctx, func(tx storage.Store) error {
		current, err := tx.GetRelease(ctx, id)
		if err != nil {
			return mapStoreError(err, "release")
		}
		if current.Status != string(model.ReleaseStatusInProgress) {
			return &ProtocolError{Code: "INVALID_PARAMS", Message: "code_review_deferrals require an in_progress to deployed transition; read the current release status"}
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
		writer, ok := tx.(storage.ReleaseCodeDeferralAuditWriter)
		if !ok {
			return fmt.Errorf("transaction does not support writing the deferral audit")
		}
		recordedAt = time.Now().UTC()
		if err := writer.AppendReleaseCodeDeferralAudits(ctx, drafts, recordedAt); err != nil {
			return err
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
		return nil, &ProtocolError{Code: "GATE_FAILED", Message: fmt.Sprintf("could not commit the code-review deferral audit and release transition: %v; resolve the failure and retry from the target checkout", err)}
	}

	logReleaseTransitionAdvisories(ctx, id, string(model.ReleaseStatusInProgress), string(model.ReleaseStatusDeployed), result)
	for _, draft := range drafts {
		slog.InfoContext(ctx, "release code-review deferral recorded",
			"audit", true, "release_id", id, "review_result_id", draft.ReviewResultID, "review_attempt_id", draft.ReviewAttemptID,
			"finding_id", draft.Finding, "task_id", draft.TaskID, "named_test", draft.NamedTest,
			"operator", draft.Operator, "reason", draft.Reason, "deploy_commit", draft.DeployCommit, "recorded_at", recordedAt)
	}
	return release, nil
}

func acceptedDeferralDrafts(result coregate.RunResult, input gates.ReleaseDeployInput, intent service.ReleaseTransitionIntent) ([]releasecode.DeferralAuditDraft, error) {
	ev := input.CodeReview
	evidence, err := releasecode.Decode(ev.LatestEvidenceJSON)
	if err != nil {
		return nil, fmt.Errorf("decode the accepted review binding: %w", err)
	}
	requested := make(map[string]releasecode.Deferral, len(intent.Deferrals))
	for _, deferral := range intent.Deferrals {
		requested[deferral.Finding] = deferral
	}

	var drafts []releasecode.DeferralAuditDraft
	for _, annotation := range result.Annotations {
		draft, ok := annotation.(releasecode.DeferralAuditDraft)
		if !ok {
			continue
		}
		if draft.Deferral != requested[draft.Finding] || draft.ReleaseID != input.ReleaseID ||
			draft.ReviewResultID != ev.LatestReviewID || draft.ReviewAttemptID != evidence.AttemptID ||
			draft.Operator != intent.Operator || draft.DeployCommit != ev.DeployCommit {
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
