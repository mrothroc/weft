package weftlocal

import (
	"errors"

	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/daemon/escalation"
)

// The bridge extracts the protocol projection. In-process callers can still
// distinguish the acquisition failure and inspect its underlying evidence.
type inboxRefusal struct {
	*ProtocolError
	cause error
}

func (e *inboxRefusal) Unwrap() []error { return []error{e.ProtocolError, e.cause} }

// InboxBusyProtocol returns nil for failures owned by other error contracts.
func InboxBusyProtocol(err error) error {
	var busy *escalation.DecisionInboxBusyError
	if !errors.As(err, &busy) {
		return nil
	}
	var existing *ProtocolError
	if errors.As(err, &existing) {
		if existing.ErrorKind() == "decision_inbox_busy" {
			return err
		}
		return nil
	}
	return &inboxRefusal{ProtocolError: &ProtocolError{
		Code: transport.ProtocolCodeConflict, Message: busy.Error(),
		Details: map[string]any{"error_kind": "decision_inbox_busy", "store": busy.Store, "remaining_budget_ms": busy.RemainingBudgetMS},
	}, cause: err}
}
