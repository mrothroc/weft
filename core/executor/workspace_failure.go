package executor

import "fmt"

// WorkspaceProvisionError identifies workspace admission/provisioning failures.
// Reporters use Reason for the machine-readable terminal reason; Unwrap preserves
// the original cause through handled or refused terminal outcomes.
type WorkspaceProvisionError struct{ Err error }

func (e *WorkspaceProvisionError) Reason() string { return EscalationReasonWorkspaceFailure }
func (e *WorkspaceProvisionError) Error() string  { return fmt.Sprintf("%s: %v", e.Reason(), e.Err) }
func (e *WorkspaceProvisionError) Unwrap() error  { return e.Err }
