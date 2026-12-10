package tasks

import (
	"context"
	"fmt"
)

// CompletionEntryPolicy opts a process into process-aware completion and
// terminal retries. Existing ProcessResolver implementations keep their entry
// contract. Implementations resolve once per invocation, before target selection.
type CompletionEntryPolicy interface {
	CompletionEntry(context.Context, *Task) (CompletionEntry, error)
}

// CompletionEntry describes the source, not a proposed transition. A terminal
// entry is an acknowledgment of an existing successful completion, never a write.
type CompletionEntry struct {
	Allowed, Terminal bool
	ProcessName       string
	LegalEntryStates  []string
}

// CompletionRetryAuthorizer authenticates an acknowledgment after live claim
// fields have been cleared. Assignment alone is not a completion receipt.
type CompletionRetryAuthorizer interface {
	AuthorizeCompletionRetry(context.Context, Actor, *Task) error
}

// CompletionRefusalError preserves completion semantics across service and wire
// adapters. Terminal target disagreement is distinct from an OCC conflict.
type CompletionRefusalError struct {
	Reason           string   `json:"reason"`
	TaskID           string   `json:"task_id"`
	CurrentStatus    Status   `json:"current_status"`
	RequestedTarget  Status   `json:"requested_target,omitempty"`
	ProcessName      string   `json:"process_name"`
	Candidates       []string `json:"candidates,omitempty"`
	LegalEntryStates []string `json:"legal_entry_states"`
	Advice           string   `json:"-"`
	Cause            error    `json:"-"`
}

func (e *CompletionRefusalError) Error() string {
	message := fmt.Sprintf("cannot complete task %s in status %q: process %q: %s (target %q, candidates %v): %v", e.TaskID, e.CurrentStatus, e.ProcessName, e.Reason, e.RequestedTarget, e.Candidates, ErrInvalid)
	if e.Advice != "" {
		message += "; " + e.Advice
	}
	if e.Cause != nil {
		message += fmt.Sprintf(": %v", e.Cause)
	}
	return message
}
func (e *CompletionRefusalError) Unwrap() []error {
	if e.Cause == nil {
		return []error{ErrInvalid}
	}
	return []error{ErrInvalid, e.Cause}
}
