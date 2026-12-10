package taskpolicy

import (
	"context"
	"fmt"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

type ReleaseGetter interface {
	GetRelease(ctx context.Context, id string) (*model.Release, error)
}

func RequireReleaseInProgress(ctx context.Context, task *model.Task, getter ReleaseGetter) error {
	_, err := ObserveReleaseInProgress(ctx, task, getter)
	return err
}

func ObserveReleaseInProgress(ctx context.Context, task *model.Task, getter ReleaseGetter) (string, error) {
	if task == nil || task.ReleaseID == "" {
		return "", nil
	}
	if getter == nil {
		return "", fmt.Errorf("task %s is assigned to release %s but release store is unavailable; pass plan_review and flip the release to in_progress before starting implementation work: %w",
			task.ID, task.ReleaseID, model.ErrInvalid)
	}

	release, err := getter.GetRelease(ctx, task.ReleaseID)
	if err != nil {
		return "", fmt.Errorf("checking release %s status for task %s: %w", task.ReleaseID, task.ID, err)
	}
	if release == nil {
		return "", fmt.Errorf("release %s referenced by task %s was not found; assign the task to an in_progress release before starting implementation work: %w",
			task.ReleaseID, task.ID, model.ErrInvalid)
	}
	if release.Status == "in_progress" {
		return release.Status, nil
	}
	return release.Status, &ReleaseStateMismatch{ReleaseID: task.ReleaseID, Status: release.Status}
}
