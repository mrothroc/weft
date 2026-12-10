package taskpolicy

import (
	"fmt"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

type ReleaseStateMismatch struct {
	ReleaseID string
	Status    string
}

func (e *ReleaseStateMismatch) Error() string {
	return fmt.Sprintf("release %s is still in %q; pass plan_review and flip to in_progress before starting implementation work: %v",
		e.ReleaseID, e.Status, model.ErrInvalid)
}

func (*ReleaseStateMismatch) Unwrap() error { return model.ErrInvalid }

type ReleaseCheckRequiredError struct{ TaskID string }

func (e *ReleaseCheckRequiredError) Error() string {
	return fmt.Sprintf("task %s must move to in_progress (or the workflow's work state) after claiming before completing", e.TaskID)
}

func (*ReleaseCheckRequiredError) Unwrap() error { return model.ErrInvalid }

type HistoricalCompletionRequiredError struct{ Status string }

func (e *HistoricalCompletionRequiredError) Error() string {
	return fmt.Sprintf("cannot create task directly in status %q; terminal records require historical import", e.Status)
}

func (*HistoricalCompletionRequiredError) Unwrap() error { return model.ErrInvalid }
