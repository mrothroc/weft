package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sync"
	coretransport "wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/redaction"
)

// HandlerFunc is the signature for embedded plugin handlers.
// It receives the request context and raw JSON params, and returns
// a raw JSON result or an error.
type HandlerFunc func(ctx context.Context, params json.RawMessage) (json.RawMessage, error)

// handlerMapKey is a struct key for the handler map, avoiding string
// concatenation overhead and eliminating collision risk.
type handlerMapKey struct {
	component string
	method    string
}

// EmbeddedTransport implements the Transport interface by dispatching
// requests directly to registered Go handler functions. No subprocess
// spawn or HTTP call — handlers run in-process.
type EmbeddedTransport struct {
	mu       sync.RWMutex
	handlers map[handlerMapKey]HandlerFunc
	closed   bool
	listenCh chan Message // pre-allocated closed channel for Listen
}

// NewEmbeddedTransport creates a new EmbeddedTransport ready for handler registration.
func NewEmbeddedTransport() *EmbeddedTransport {
	ch := make(chan Message)
	close(ch)
	return &EmbeddedTransport{
		handlers: make(map[handlerMapKey]HandlerFunc),
		listenCh: ch,
	}
}

// RegisterHandler registers a handler function for the given component and method.
// If a handler is already registered for the same component/method pair, it is replaced.
// Returns an error if fn is nil.
func (t *EmbeddedTransport) RegisterHandler(component string, method string, fn HandlerFunc) error {
	if fn == nil {
		return fmt.Errorf("plugin: RegisterHandler called with nil HandlerFunc for %s/%s", component, method)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.handlers[handlerMapKey{component, method}] = fn
	return nil
}

// Send dispatches a request to the registered handler and returns the response.
// Returns a *ProtocolError if no handler is registered or the handler returns an error.
func (t *EmbeddedTransport) Send(ctx context.Context, req *Request) (resp *Response, err error) {
	if admissionErr := validateInheritedTaskToken(); admissionErr != nil {
		return nil, admissionErr
	}
	_, admissionErr := requestSecretInventory(req, os.Environ())
	if admissionErr != nil {
		return nil, admissionErr
	}
	if progress := ProgressFromContext(ctx); progress != nil {
		ctx = WithProgress(ctx, func(message string) { progress(redactSecretValues(redaction.Issued.Matcher(), message)) })
	}
	// Registered before panic recovery so normalization sees the recovered error.
	defer func() { resp, err = sanitizePluginIngress(redaction.Issued.Matcher(), resp, err) }()
	if req == nil {
		return nil, &ProtocolError{Code: ProtocolCodeInvalidRequest, Message: "request is nil"}
	}

	t.mu.RLock()
	if t.closed {
		t.mu.RUnlock()
		return nil, &ProtocolError{Code: "CLOSED", Message: "transport is closed"}
	}

	key := handlerMapKey{req.Component, req.Method}
	fn, ok := t.handlers[key]
	t.mu.RUnlock()

	if !ok {
		return nil, &ProtocolError{
			Code:    "NOT_FOUND",
			Message: fmt.Sprintf("no handler registered for %s/%s", req.Component, req.Method),
		}
	}

	// Recover from panics in handlers to prevent crashing the host process.
	defer func() {
		if r := recover(); r != nil {
			resp = nil
			err = &ProtocolError{
				Code:    "HANDLER_PANIC",
				Message: fmt.Sprintf("handler panicked: %v", r),
			}
		}
	}()

	ctx, err = coretransport.WithRequestRuntimeContext(ctx, req.RuntimeContext)
	if err != nil {
		return nil, err
	}
	result, err := fn(ctx, req.Params)
	if err != nil {
		// If the handler returned a ProtocolError (possibly wrapped), pass it through.
		var pe *ProtocolError
		if errors.As(err, &pe) {
			return nil, pe
		}
		return nil, &ProtocolError{
			Code:    "HANDLER_ERROR",
			Message: err.Error(),
		}
	}

	return &Response{
		Type:      TypeResponse,
		RequestID: req.RequestID,
		Result:    result,
	}, nil
}

// Listen returns a pre-allocated closed channel. The embedded transport does not
// produce async messages — all communication is synchronous via Send.
func (t *EmbeddedTransport) Listen(_ context.Context) <-chan Message {
	return t.listenCh
}

// Close marks the transport as closed. Subsequent Send calls will return an error.
func (t *EmbeddedTransport) Close() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.closed = true
	return nil
}

// Compile-time check that EmbeddedTransport implements Transport.
var _ Transport = (*EmbeddedTransport)(nil)
