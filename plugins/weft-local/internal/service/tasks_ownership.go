package service

import "wefthq.dev/weft/plugins/weft-local/internal/model"

// TaskOwnerMismatch is emitted only by a real claimant comparison, never by
// matching diagnostics or treating all forbidden operations as lease loss.
type TaskOwnerMismatch struct{ TaskID string }

func (e *TaskOwnerMismatch) Error() string { return "task owner mismatch" }
func (e *TaskOwnerMismatch) Unwrap() error { return model.ErrForbidden }
