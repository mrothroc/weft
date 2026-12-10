package tasks

import (
	"fmt"
	"strings"
)

// IsStaleEmptyClaim reports whether a task has a blank owner in an active state.
// Under the default process, claimed and in_progress are the active states;
// an empty claim on todo or terminal states is a normal unclaimed task.
func IsStaleEmptyClaim(task *Task) bool {
	if task == nil {
		return false
	}
	return strings.TrimSpace(task.ClaimedBy) == "" && (task.Status == StatusClaimed || task.Status == StatusInProgress)
}

// StaleEmptyClaimError names the recovery for an active task whose claim has
// no owner. Callers select it only after refusing claim or ownership, and pass
// their existing sentinel so the diagnostic does not change error classification.
func StaleEmptyClaimError(taskID string, status Status, sentinel error) error {
	return fmt.Errorf("task %s has a stale (empty) claim in status %q; any agent may release it: run tasks release, then tasks claim: %w",
		taskID, status, sentinel)
}
