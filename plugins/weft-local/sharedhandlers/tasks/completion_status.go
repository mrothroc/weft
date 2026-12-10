package tasks

import (
	"context"
	"fmt"
)

// completionStatusError gives read-only recovery advice at the entry-state
// refusal. Claimability selects advice; its errors never replace ErrInvalid.
func (h *Handler) completionStatusError(ctx context.Context, current *Task, entries ...CompletionEntry) error {
	if len(entries) != 0 && entries[0].ProcessName != "" {
		entry := entries[0]
		advice := fmt.Sprintf("complete requires one of %q; read back with tasks get before retrying", entry.LegalEntryStates)
		if claimable, err := h.Process.IsClaimable(ctx, current); err == nil && claimable {
			advice = "claim it first, then " + advice
		}
		return &CompletionRefusalError{TaskID: current.ID, CurrentStatus: current.Status, ProcessName: entry.ProcessName, LegalEntryStates: entry.LegalEntryStates, Reason: "invalid_completion_source", Advice: advice}
	}
	if current.Status == StatusCompleted {
		return fmt.Errorf("task %s is already completed; read back with tasks get (and tasks list_status_history for the completion summary) before taking any further action: %w", current.ID, ErrInvalid)
	}
	if claimable, err := h.Process.IsClaimable(ctx, current); err == nil && claimable {
		return fmt.Errorf("cannot complete task in status %q: claim it first (tasks claim with your agent_id), then complete with a non-blank summary; complete requires %q or %q: %w", current.Status, StatusClaimed, StatusInProgress, ErrInvalid)
	}
	return fmt.Errorf("cannot complete task in status %q: complete requires %q or %q; read back with tasks get before retrying: %w", current.Status, StatusClaimed, StatusInProgress, ErrInvalid)
}
