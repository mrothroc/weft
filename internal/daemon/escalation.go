package daemon

import (
	"context"
	"errors"
	"fmt"
	"sync"
)

// ErrNoHandler is returned when no handler is registered for a given entity type.
var ErrNoHandler = errors.New("no escalation handler registered for entity type")

// EscalationRequest represents a generic escalation that can apply to any
// entity type. It is not coupled to SDLC concepts — the EntityType and Reason
// fields are free-form strings that callers define for their domain.
type EscalationRequest struct {
	// EntityType identifies the kind of entity being escalated (e.g.,
	// "deployment", "alert", "pipeline", "infrastructure").
	EntityType string

	// EntityID is the unique identifier of the specific entity instance.
	EntityID string

	// Reason is a machine-readable escalation reason (e.g.,
	// "requires_approval", "threshold_breach", "timeout").
	Reason string

	// Question is a human-readable description of what needs attention.
	Question string

	// Options lists the possible responses, if the escalation is a choice.
	Options []string

	// Source identifies the component that raised the escalation.
	Source string

	// Metadata carries arbitrary key-value pairs for domain-specific context.
	Metadata map[string]string
}

// EscalationResult is the outcome of handling an escalation.
type EscalationResult struct {
	// Handled indicates whether the handler successfully processed the
	// escalation. A false value with a nil error means the handler chose
	// not to act.
	Handled bool

	// Message is a human-readable summary of what the handler did.
	Message string

	// Metadata carries arbitrary key-value pairs from the handler response.
	Metadata map[string]string
}

// EscalationHandler processes an escalation request for a specific entity type.
// Implementations are registered on the EscalationRouter by entity type.
type EscalationHandler interface {
	HandleEscalation(ctx context.Context, req EscalationRequest) (*EscalationResult, error)
}

// EscalationHandlerFunc is an adapter that allows ordinary functions to be used
// as EscalationHandler values.
type EscalationHandlerFunc func(ctx context.Context, req EscalationRequest) (*EscalationResult, error)

// HandleEscalation calls the underlying function.
func (f EscalationHandlerFunc) HandleEscalation(ctx context.Context, req EscalationRequest) (*EscalationResult, error) {
	return f(ctx, req)
}

// EscalationRouter dispatches escalation requests to the handler registered
// for the request's entity type. It is safe for concurrent use.
type EscalationRouter struct {
	mu       sync.RWMutex
	handlers map[string]EscalationHandler
}

// NewEscalationRouter creates a new router with no handlers registered.
func NewEscalationRouter() *EscalationRouter {
	return &EscalationRouter{
		handlers: make(map[string]EscalationHandler),
	}
}

// Register adds or replaces the handler for the given entity type.
func (r *EscalationRouter) Register(entityType string, handler EscalationHandler) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.handlers[entityType] = handler
}

// Handle routes the escalation request to the handler registered for
// req.EntityType. Returns ErrNoHandler if no handler is registered.
func (r *EscalationRouter) Handle(ctx context.Context, req EscalationRequest) (*EscalationResult, error) {
	r.mu.RLock()
	handler, ok := r.handlers[req.EntityType]
	r.mu.RUnlock()

	if !ok {
		return nil, fmt.Errorf("%w: %q", ErrNoHandler, req.EntityType)
	}

	return handler.HandleEscalation(ctx, req)
}
