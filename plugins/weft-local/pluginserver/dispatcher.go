package pluginserver

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
)

// MethodHandler handles a single (component, method) pair.
type MethodHandler func(ctx context.Context, params json.RawMessage) (json.RawMessage, error)

// daemonMethod is a (method, handler) pair registered on the "daemon" protocol
// component.
type daemonMethod struct {
	method  string
	handler MethodHandler
}

// registerDaemonMethods registers a set of daemon-component method handlers and
// returns the single-element component slice used for InitResponse merge. The
// per-bridge Register*Handlers functions share this instead of each repeating
// the identical construct-loop-and-return boilerplate.
func registerDaemonMethods(r *Registry, methods []daemonMethod) []string {
	for _, m := range methods {
		r.Register(hostproto.ComponentDaemon, m.method, m.handler)
	}
	return []string{hostproto.ComponentDaemon}
}

type handlerKey struct {
	Component, Method string
}

// Registry dispatches transport requests to registered (component, method)
// handlers. It implements transport.Dispatcher.
type Registry struct {
	mu           sync.RWMutex
	handlers     map[handlerKey]MethodHandler
	shutdownHook func(ctx context.Context) error
}

var _ transport.ShutdownDispatcher = (*Registry)(nil)

// NewRegistry creates an empty Registry.
func NewRegistry() *Registry {
	return &Registry{
		handlers: make(map[handlerKey]MethodHandler),
	}
}

// Register adds a handler for (component, method).
func (r *Registry) Register(component, method string, h MethodHandler) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.handlers[key(component, method)] = h
}

// DaemonMethods lists the registered daemon methods in unspecified order.
func (r *Registry) DaemonMethods() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var methods []string
	for key := range r.handlers {
		if key.Component == hostproto.ComponentDaemon {
			methods = append(methods, key.Method)
		}
	}
	return methods
}

func (r *Registry) hasMethods(component string, methods []string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, method := range methods {
		if r.handlers[key(component, method)] == nil {
			return false
		}
	}
	return true
}

// SetShutdownHook sets the optional hook invoked during transport shutdown.
func (r *Registry) SetShutdownHook(h func(ctx context.Context) error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.shutdownHook = h
}

// HandleRequest implements transport.Dispatcher.
func (r *Registry) HandleRequest(ctx context.Context, requestID, component, method string, params json.RawMessage) (json.RawMessage, error) {
	r.mu.RLock()
	h, ok := r.handlers[key(component, method)]
	r.mu.RUnlock()
	if !ok {
		return nil, &transport.ProtocolError{
			Code:    "NOT_FOUND",
			Message: fmt.Sprintf("no handler for component=%s method=%s", component, method),
			Details: map[string]any{
				daemonproto.ErrorKindDetailKey: daemonproto.ErrorKindMethodNotFound,
				"request_id":                   requestID,
				"component":                    component,
				"method":                       method,
			},
		}
	}
	return h(ctx, params)
}

// HandleShutdown implements transport.ShutdownDispatcher.
func (r *Registry) HandleShutdown(ctx context.Context) error {
	r.mu.RLock()
	h := r.shutdownHook
	r.mu.RUnlock()
	if h == nil {
		return nil
	}
	return h(ctx)
}

func key(component, method string) handlerKey {
	return handlerKey{Component: component, Method: method}
}
