package service

import (
	"fmt"
	"sort"
	"strings"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

// allStatuses is the canonical list of valid task statuses.
var allStatuses = model.TaskStatusesTyped()

// transitions maps each status to the set of statuses it can transition to.
// The "cancelled" target is implicitly added for all statuses (except
// cancelled itself) in init().
var transitions = map[model.TaskStatus]map[model.TaskStatus]bool{
	model.TaskStatusTodo: {
		model.TaskStatusClaimed:     true,
		model.TaskStatusNeedsDesign: true,
		model.TaskStatusBlocked:     true,
	},
	model.TaskStatusClaimed: {
		model.TaskStatusInProgress:  true,
		model.TaskStatusNeedsDesign: true,
		model.TaskStatusTodo:        true,
		model.TaskStatusBlocked:     true,
	},
	model.TaskStatusInProgress: {
		model.TaskStatusVerified:  true,
		model.TaskStatusReviewing: true,
		model.TaskStatusEscalated: true,
		model.TaskStatusBlocked:   true,
		model.TaskStatusTodo:      true,
	},
	model.TaskStatusVerified: {
		model.TaskStatusReviewing:       true,
		model.TaskStatusEscalated:       true,
		model.TaskStatusWaitingForHuman: true,
		model.TaskStatusInProgress:      true,
		model.TaskStatusTodo:            true,
	},
	model.TaskStatusReviewing: {
		model.TaskStatusCompleted:  true,
		model.TaskStatusEscalated:  true,
		model.TaskStatusInProgress: true,
		model.TaskStatusTodo:       true,
	},
	model.TaskStatusEscalated: {
		model.TaskStatusInProgress: true,
	},
	model.TaskStatusWaitingForHuman: {
		model.TaskStatusInProgress: true,
	},
	model.TaskStatusNeedsDesign: {
		model.TaskStatusDesignReady: true,
		model.TaskStatusEscalated:   true,
		model.TaskStatusClaimed:     true,
		model.TaskStatusTodo:        true,
	},
	model.TaskStatusDesignReady: {
		model.TaskStatusReadyForImplementation: true,
		model.TaskStatusEscalated:              true,
		model.TaskStatusNeedsDesign:            true,
	},
	model.TaskStatusReadyForImplementation: {
		model.TaskStatusEscalated: true,
		model.TaskStatusClaimed:   true,
		model.TaskStatusTodo:      true,
	},
	model.TaskStatusBlocked: {
		model.TaskStatusEscalated: true,
		model.TaskStatusTodo:      true,
	},
	model.TaskStatusCompleted: {
		model.TaskStatusTodo: true,
	},
	model.TaskStatusCancelled: {
		model.TaskStatusTodo: true,
	},
}

func init() {
	// Any status can transition to "cancelled" (except cancelled itself).
	for status, targets := range transitions {
		if status != model.TaskStatusCancelled {
			targets[model.TaskStatusCancelled] = true
		}
	}
}

// Deprecated: Use TaskService.isValidTransition which delegates to the process StateMachine.
// Kept for backward compatibility with CLI commands that construct TaskService without a StateMachine.
//
// ValidTransition checks whether a status transition is allowed.
// Returns false for unknown statuses and same-status transitions.
func ValidTransition(from, to model.TaskStatus) bool {
	if from == to {
		return false
	}
	targets, ok := transitions[from]
	if !ok {
		return false
	}
	return targets[to]
}

// ValidTransitionMessage returns a human-readable error message listing
// valid transitions from the given status.
func ValidTransitionMessage(from model.TaskStatus) string {
	targets, ok := transitions[from]
	if !ok {
		return fmt.Sprintf("unknown status %q; no valid transitions defined", from)
	}

	valid := make([]string, 0, len(targets))
	for t := range targets {
		valid = append(valid, string(t))
	}
	sort.Strings(valid)

	return fmt.Sprintf("status %q can transition to: %s", from, strings.Join(valid, ", "))
}

// AllStatuses returns all valid task statuses.
func AllStatuses() []model.TaskStatus {
	result := make([]model.TaskStatus, len(allStatuses))
	copy(result, allStatuses)
	return result
}
