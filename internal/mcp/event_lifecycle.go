package mcp

import (
	"encoding/json"
	"strings"
	"time"

	"wefthq.dev/weft/internal/taskevents"
)

// defaultEventPollInterval is the cadence the protocol-backed task
// lifecycle subscriber polls the daemon component at. It is provider-
// neutral (no transport detail) and shared by ProtocolEventSubscriber.
const defaultEventPollInterval = 2 * time.Second

// isTerminalTaskEvent reports whether a task lifecycle event type is one
// of the terminal transitions (cancelled/completed/failed/escalated).
func isTerminalTaskEvent(eventType string) bool {
	switch eventType {
	case taskevents.TaskEventCancelled, taskevents.TaskEventCompleted, taskevents.TaskEventFailed, taskevents.TaskEventEscalated:
		return true
	default:
		return false
	}
}

// isTerminalLifecycleEvent reports whether an event represents a terminal
// task transition, checking both the event type and an embedded status
// payload (some sources carry the terminal state only in the payload).
func isTerminalLifecycleEvent(evt taskevents.Event) bool {
	if isTerminalTaskEvent(evt.Type) {
		return true
	}

	if len(evt.Payload) == 0 {
		return false
	}

	var payload struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(evt.Payload, &payload); err != nil {
		return false
	}

	switch strings.TrimSpace(payload.Status) {
	case "cancelled", "completed", "failed", "escalated":
		return true
	default:
		return false
	}
}
