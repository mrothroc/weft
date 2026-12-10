package plugin

import (
	"context"
	"encoding/json"
)

// Message is a generic async message received from a plugin via Listen.
type Message struct {
	Type string          `json:"type"` // "progress", "log", "heartbeat", etc.
	Data json.RawMessage `json:"data"`
}

// ProgressFunc is called when a plugin sends a progress message during a
// long-running operation. It is keyed to a specific request via context.
type ProgressFunc func(message string)

type progressContextKey struct{}

// WithProgress returns a context that carries a ProgressFunc. A transport
// implementation extracts this in Send and routes matching progress messages to
// the callback instead of writing to stderr.
func WithProgress(ctx context.Context, fn ProgressFunc) context.Context {
	return context.WithValue(ctx, progressContextKey{}, fn)
}

// ProgressFromContext extracts a ProgressFunc from the context, or nil.
func ProgressFromContext(ctx context.Context) ProgressFunc {
	fn, _ := ctx.Value(progressContextKey{}).(ProgressFunc)
	return fn
}

// Transport is the interface for communicating with a plugin.
type Transport interface {
	Send(ctx context.Context, req *Request) (*Response, error)
	// Listen returns a channel of async messages (progress, logs, heartbeats).
	// The channel is closed when the transport is closed or the context is cancelled.
	// Implementations that don't support async messages return a closed channel.
	Listen(ctx context.Context) <-chan Message
	Close() error
}
