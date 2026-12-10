package taskpolicy

import (
	"context"
	"fmt"
	"strings"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/taskaudit"
)

const (
	ReleaseAdditionApprover      = "release_addition_approved_by"
	ReleaseAdditionReason        = "release_addition_reason"
	ReleaseAdditionRequired      = "release_addition_approval_required"
	ReleaseAdditionIncomplete    = "release_addition_approval_incomplete"
	ReleaseAdditionNotApplicable = "release_addition_approval_not_applicable"
	ReleaseAdditionTaskCommand   = "release_addition_requires_task_command"
	ReleaseAdditionUnavailable   = "release_addition_unavailable"
)

type ReleaseAdditionError struct {
	Kind      string
	ReleaseID string
}

func (e *ReleaseAdditionError) Error() string {
	switch e.Kind {
	case ReleaseAdditionRequired:
		return fmt.Sprintf("release %s is in progress. Supply release_addition_approved_by and release_addition_reason for this task addition using --release-addition-approved-by and --release-addition-reason on the CLI", e.ReleaseID)
	case ReleaseAdditionIncomplete:
		return "release_addition_approved_by and release_addition_reason are both required together as nonblank values for one release addition"
	case ReleaseAdditionNotApplicable:
		return "omit release_addition_approved_by and release_addition_reason. They apply only when this action adds a task to an in-progress release"
	case ReleaseAdditionTaskCommand:
		return fmt.Sprintf("release %s is in progress. Use an individual tasks create or tasks update with release_addition_approved_by and release_addition_reason", e.ReleaseID)
	default:
		return "release addition admission is unavailable. Retry after transactional task storage is available"
	}
}

func (e *ReleaseAdditionError) Unwrap() error {
	if e.Kind == ReleaseAdditionUnavailable {
		return model.ErrServiceUnavailable
	}
	return model.ErrInvalid
}

type ReleaseAdditionApproval struct {
	ApprovedBy *string
	Reason     *string
}

func (a ReleaseAdditionApproval) Normalize() (taskaudit.ApprovalPair, error) {
	if a.ApprovedBy == nil && a.Reason == nil {
		return taskaudit.ApprovalPair{}, nil
	}
	var pair taskaudit.ApprovalPair
	if a.ApprovedBy != nil {
		pair.ApprovedBy = *a.ApprovedBy
	}
	if a.Reason != nil {
		pair.Reason = *a.Reason
	}
	normalized, err := pair.Normalize(ReleaseAdditionApprover, ReleaseAdditionReason)
	if err != nil {
		return taskaudit.ApprovalPair{}, fmt.Errorf("%w: %w", &ReleaseAdditionError{Kind: ReleaseAdditionIncomplete}, err)
	}
	if normalized.ApprovedBy == "" {
		return taskaudit.ApprovalPair{}, &ReleaseAdditionError{Kind: ReleaseAdditionIncomplete}
	}
	return normalized, nil
}

// CheckReleaseAddition applies policy to the actual change of release membership.
func CheckReleaseAddition(ctx context.Context, reader ReleaseGetter, previous, destination string, pair taskaudit.ApprovalPair, taskCommand bool) error {
	destination = strings.TrimSpace(destination)
	if destination != "" && destination != strings.TrimSpace(previous) {
		release, err := reader.GetRelease(ctx, destination)
		if err != nil {
			return err
		}
		if release == nil || !model.IsReleaseStatus(release.Status) {
			return &ReleaseAdditionError{Kind: ReleaseAdditionUnavailable, ReleaseID: destination}
		}
		if release.Status == string(model.ReleaseStatusInProgress) {
			if !taskCommand {
				return &ReleaseAdditionError{Kind: ReleaseAdditionTaskCommand, ReleaseID: destination}
			}
			if pair.ApprovedBy == "" {
				return &ReleaseAdditionError{Kind: ReleaseAdditionRequired, ReleaseID: destination}
			}
			return nil
		}
	}
	if pair.ApprovedBy != "" {
		return &ReleaseAdditionError{Kind: ReleaseAdditionNotApplicable, ReleaseID: destination}
	}
	return nil
}
