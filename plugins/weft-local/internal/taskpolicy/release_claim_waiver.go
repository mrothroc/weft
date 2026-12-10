package taskpolicy

import (
	"context"
	"errors"
	"fmt"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/taskaudit"
)

type releaseApprovalKey struct{}

func NormalizeReleaseClaimApproval(pair taskaudit.ApprovalPair) (taskaudit.ApprovalPair, error) {
	approval, err := pair.Normalize("claim_waiver_approved_by", "claim_waiver_reason")
	if err != nil {
		return taskaudit.ApprovalPair{}, fmt.Errorf("%w for a release claim waiver: %w", err, model.ErrInvalid)
	}
	return approval, nil
}

// WithReleaseClaimApproval supplies the already normalized pair only while
// evaluating an individual mutation's preconditions.
func WithReleaseClaimApproval(ctx context.Context, approval taskaudit.ApprovalPair) context.Context {
	if approval == (taskaudit.ApprovalPair{}) {
		return ctx
	}
	return context.WithValue(ctx, releaseApprovalKey{}, approval)
}

func RequireReleaseAdmission(ctx context.Context, task *model.Task, getter ReleaseGetter) error {
	err := RequireReleaseInProgress(ctx, task, getter)
	var mismatch *ReleaseStateMismatch
	if approval, ok := ctx.Value(releaseApprovalKey{}).(taskaudit.ApprovalPair); ok &&
		approval != (taskaudit.ApprovalPair{}) && errors.As(err, &mismatch) {
		return nil
	}
	return err
}
