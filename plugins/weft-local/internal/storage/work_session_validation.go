package storage

import (
	"fmt"
	"strings"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

// ValidateBeginWorkSession enforces the at-least-one-target invariant and
// the agent_id non-empty rule. It returns model.ErrInvalid wrapping a human
// description on failure.
func ValidateBeginWorkSession(p model.BeginWorkSession) error {
	if strings.TrimSpace(p.AgentID) == "" {
		return fmt.Errorf("BeginWorkSession: agent_id is required: %w", model.ErrInvalid)
	}
	if strings.TrimSpace(p.TaskID) == "" && strings.TrimSpace(p.ReleaseID) == "" {
		return fmt.Errorf("BeginWorkSession: at least one of task_id or release_id is required: %w", model.ErrInvalid)
	}
	return nil
}

// ValidateEndWorkSession enforces that the requested terminal status is one
// of the allowed terminal values. Active is rejected (it would be a
// no-op masquerading as a terminal transition); unknown values are rejected.
func ValidateEndWorkSession(p model.EndWorkSession) error {
	switch p.Status {
	case model.WorkSessionStatusEnded, model.WorkSessionStatusAbandoned, model.WorkSessionStatusRevoked, model.WorkSessionStatusCancelled:
		return nil
	default:
		return fmt.Errorf("EndWorkSession: status must be 'ended', 'abandoned', 'revoked' or 'cancelled' (got %q): %w", p.Status, model.ErrInvalid)
	}
}
