package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"sync"
	"wefthq.dev/weft/core/jsonstrict"
)

// toolInvocation is the expected JSON structure for tool handle params.
type toolInvocation struct {
	Tool      string          `json:"tool"`
	Arguments json.RawMessage `json:"arguments"`
}

// ToolHandlerFunc handles a tool invocation and returns the result as JSON.
type ToolHandlerFunc func(ctx context.Context, arguments json.RawMessage) (json.RawMessage, error)

// ownedHandler pairs a tool's handler with the plugin name that owns it.
// Owner-aware operations (UnregisterOwner, ReplaceOwned) use the owner field
// to scope mutations to a specific plugin's contributions.
type ownedHandler struct {
	owner string
	fn    ToolHandlerFunc
}

// ToolsHandler dispatches tool invocations to registered handler functions.
// It implements the "tools" component of the plugin stdio protocol.
//
// As of v7 P4, registrations track an owning plugin name so that ownership
// changes (a mode flip handing the "review" component from weft-local to
// an installed cloud plugin) can atomically swap which plugin's handler answers a tool
// invocation. Existing in-flight invocations keep running on the captured
// handler closure they fetched at dispatch time and complete on the old
// handler — there is no abort mid-call.
type ToolsHandler struct {
	mu       sync.RWMutex
	handlers map[string]ownedHandler
}

// NewToolsHandler creates an empty ToolsHandler.
func NewToolsHandler() *ToolsHandler {
	return &ToolsHandler{
		handlers: make(map[string]ownedHandler),
	}
}

// WrapMCPTool creates a ToolHandlerFunc that delegates to an existing MCP tool's
// Handle method. This bridges the plugin tool protocol with core MCP tools,
// allowing them to be registered in the ToolsHandler without code changes.
func WrapMCPTool(handle func(ctx context.Context, args map[string]any) (json.RawMessage, error)) ToolHandlerFunc {
	return func(ctx context.Context, args json.RawMessage) (json.RawMessage, error) {
		var arguments map[string]any
		if err := json.Unmarshal(args, &arguments); err != nil {
			return nil, err
		}
		return handle(ctx, arguments)
	}
}

// Register adds a handler for the named tool with no recorded owner. Returns
// an error on duplicate.
//
// Deprecated: use RegisterOwned with the owning plugin name so ownership
// changes (mode flip, login/logout) can swap the registration cleanly. The
// no-owner shape is preserved for callers (e.g. tests, core-owned tools)
// whose registrations are static for the lifetime of the process.
func (h *ToolsHandler) Register(name string, handler ToolHandlerFunc) error {
	return h.RegisterOwned("", name, handler)
}

// RegisterOwned adds a handler for the named tool, recording the owning
// plugin so subsequent UnregisterOwner / ReplaceOwned calls can target the
// registration. Returns an error if (name) is already registered, regardless
// of owner — duplicate handlers for one tool name remain disallowed.
func (h *ToolsHandler) RegisterOwned(owner, name string, handler ToolHandlerFunc) error {
	if name == "" {
		return fmt.Errorf("tool name is required")
	}
	if handler == nil {
		return fmt.Errorf("handler is required for tool %q", name)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if existing, ok := h.handlers[name]; ok {
		return fmt.Errorf("duplicate tool handler: %q (existing owner: %q, new owner: %q)", name, existing.owner, owner)
	}
	h.handlers[name] = ownedHandler{owner: owner, fn: handler}
	return nil
}

// ReplaceOwned atomically swaps the handler for an existing registration
// owned by the given plugin. Errors if the tool is not registered or if the
// existing owner does not match. Used by hot-reload paths that want to
// refresh a handler closure without going through Unregister/Register.
//
// Atomic semantics: ReplaceOwned takes the write lock around the swap, so any
// dispatch that has already snapshotted the handler under the read lock
// continues to run against the old closure; new dispatches see the new
// closure as soon as the write lock releases.
func (h *ToolsHandler) ReplaceOwned(owner, name string, handler ToolHandlerFunc) error {
	if handler == nil {
		return fmt.Errorf("handler is required for tool %q", name)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	existing, ok := h.handlers[name]
	if !ok {
		return fmt.Errorf("tool %q is not registered", name)
	}
	if existing.owner != owner {
		return fmt.Errorf("cannot replace tool %q: owner mismatch (existing %q, requested %q)", name, existing.owner, owner)
	}
	h.handlers[name] = ownedHandler{owner: owner, fn: handler}
	return nil
}

// UnregisterOwner removes every registration owned by the given plugin name
// and returns the names of the tools that were removed. Used during a
// reconcile when a plugin loses ownership of a component — the orchestrator
// drops the registrations associated with the loser so the new owner can
// register cleanly without a duplicate-name error.
//
// Hot-reload semantics: in-flight invocations that have already captured the
// handler closure under the read lock complete normally; only NEW dispatches
// after UnregisterOwner returns will fail with UNKNOWN_TOOL. Callers that
// expect new invocations to land on a different plugin must call
// RegisterOwned for the new owner before re-exposing the tool through the
// MCP catalog.
func (h *ToolsHandler) UnregisterOwner(owner string) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var removed []string
	for name, oh := range h.handlers {
		if oh.owner == owner {
			delete(h.handlers, name)
			removed = append(removed, name)
		}
	}
	sort.Strings(removed)
	return removed
}

// OwnerOf returns the recorded owner for a registered tool, or "" when the
// tool is unregistered. The empty string is also a legitimate owner value
// (used by the no-owner Register shim and by core-owned registrations); use
// the second return value to distinguish "no owner recorded" from
// "unregistered".
func (h *ToolsHandler) OwnerOf(name string) (string, bool) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	oh, ok := h.handlers[name]
	if !ok {
		return "", false
	}
	return oh.owner, true
}

// RegisteredTools returns a snapshot of currently registered tool names in
// alphabetical order. Useful for composition tests that assert the set of
// registered tools matches expectations after a mode flip.
func (h *ToolsHandler) RegisteredTools() []string {
	h.mu.RLock()
	defer h.mu.RUnlock()
	out := make([]string, 0, len(h.handlers))
	for name := range h.handlers {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// HandlerFunc returns a HandlerFunc compatible with EmbeddedTransport.RegisterHandler.
//
//	transport.RegisterHandler("tools", "handle", toolsHandler.HandlerFunc())
func (h *ToolsHandler) HandlerFunc() HandlerFunc {
	return func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var inv toolInvocation
		if err := jsonstrict.Decode(params, &inv, jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth), jsonstrict.WithMaxBytes(jsonstrict.OpenMaxBytes)); err != nil {
			return nil, &ProtocolError{
				Code:    "INVALID_PARAMS",
				Message: fmt.Sprintf("failed to parse tool invocation: %v", err),
				Details: map[string]any{"error_kind": "strict_json_upgrade_required", "rule": err.(*jsonstrict.Error).Rule},
			}
		}

		// Snapshot the handler under the read lock, then release before
		// invoking. The captured closure preserves in-flight semantics: an
		// UnregisterOwner / ReplaceOwned that happens after this point does
		// not affect this invocation.
		h.mu.RLock()
		oh, ok := h.handlers[inv.Tool]
		h.mu.RUnlock()

		if !ok {
			h.mu.RLock()
			names := make([]string, 0, len(h.handlers))
			for n := range h.handlers {
				names = append(names, n)
			}
			h.mu.RUnlock()
			sort.Strings(names)
			return nil, &ProtocolError{
				Code:    "UNKNOWN_TOOL",
				Message: fmt.Sprintf("unknown tool %q; available: %v", inv.Tool, names),
				Details: map[string]any{
					"available_tools": names,
					"next_action":     "refresh the tool catalog or choose one of the available tools",
				},
			}
		}

		return oh.fn(ctx, inv.Arguments)
	}
}
