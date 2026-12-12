package mcp

import (
	"errors"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/daemon/escalation"
)

// Reconstruct the diagnostic. A remote provider controls both its text and
// its details map. Neither is safe to echo as a local storage diagnostic.
func inboxBusyResult(err error) *gomcp.CallToolResult {
	var busy *escalation.DecisionInboxBusyError
	var pe *transport.ProtocolError
	if !errors.As(err, &busy) {
		if !errors.As(err, &pe) || pe.ErrorKind() != "decision_inbox_busy" {
			return nil
		}
		busy = &escalation.DecisionInboxBusyError{RemainingBudgetMS: -1}
		if pe.Code == transport.ProtocolCodeConflict {
			busy.Store, _ = pe.Details["store"].(string)
			switch value := pe.Details["remaining_budget_ms"].(type) {
			case int64:
				busy.RemainingBudgetMS = value
			case int:
				busy.RemainingBudgetMS = int64(value)
			case float64:
				if value >= 0 && value <= float64(escalation.InboxBudgetLimit.Milliseconds()) && float64(int64(value)) == value {
					busy.RemainingBudgetMS = int64(value)
				}
			}
		}
	}
	switch busy.Store {
	case "daemon.db", escalation.InboxStore, "sdlc.db", "sdlc.db/pending_escalations":
		if busy.RemainingBudgetMS >= 0 && busy.RemainingBudgetMS <= escalation.InboxBudgetLimit.Milliseconds() {
			return protocolErrorResult(transport.ProtocolCodeConflict, busy.Error(), map[string]any{"error_kind": "decision_inbox_busy", "store": busy.Store, "remaining_budget_ms": busy.RemainingBudgetMS})
		}
	}
	return protocolErrorResult("INTERNAL", "invalid inbox diagnostic", nil)
}
