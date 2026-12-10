package event

import (
	"context"
	"encoding/json"
	"fmt"
)

// EscalationRouter routes escalation notifications through the plugin system.
// This is the interface the cloud notifier depends on, typically satisfied by
// plugin.ComponentRouter.
type EscalationRouter interface {
	HasEscalationProvider() bool
	RouteEscalation(ctx context.Context, req *EscalationRouteRequest) error
}

// EscalationRouteRequest contains the serialized notification for routing.
type EscalationRouteRequest struct {
	Method  string
	Payload json.RawMessage
}

// CloudEscalationNotifier implements EscalationNotifier by routing
// notifications through an EscalationRouter (e.g., ComponentRouter → HTTP
// transport → BFF → web dashboard). Used in Mode 3.
type CloudEscalationNotifier struct {
	router EscalationRouter
}

// NewCloudEscalationNotifier creates a notifier that routes escalation
// notifications through the given router. The router is typically a
// plugin.ComponentRouter with an active escalations provider.
func NewCloudEscalationNotifier(router EscalationRouter) *CloudEscalationNotifier {
	return &CloudEscalationNotifier{router: router}
}

// NotifyEscalation sends the escalation notification through the router.
// Returns nil without sending if no escalation provider is available.
func (n *CloudEscalationNotifier) NotifyEscalation(ctx context.Context, notification EscalationNotification) error {
	if !n.router.HasEscalationProvider() {
		return nil
	}

	payload, err := json.Marshal(notification)
	if err != nil {
		return fmt.Errorf("marshaling escalation notification: %w", err)
	}

	return n.router.RouteEscalation(ctx, &EscalationRouteRequest{
		Method:  EscalationNotifyMethod,
		Payload: payload,
	})
}

// LocalEscalationNotifier is a no-op notifier for Mode 1/2. Escalations are
// stored in the local escalation table and surfaced via MCP task queries.
// No external notification is needed.
type LocalEscalationNotifier struct{}

// NotifyEscalation is a no-op for Mode 1/2; escalations are surfaced via MCP.
func (n *LocalEscalationNotifier) NotifyEscalation(_ context.Context, _ EscalationNotification) error {
	return nil
}
