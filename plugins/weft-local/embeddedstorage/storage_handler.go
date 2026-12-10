package embeddedstorage

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"

	"wefthq.dev/weft/internal/readverb"

	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storeinit"
)

// storageMethodKey identifies a specific storage operation by its protocol
// method and entity name (projects, tasks, etc.).
type storageMethodKey struct {
	method string
	entity string
}

// storageDispatcher maintains a map of (method, entity) -> HandlerFunc for
// routing incoming storage protocol requests to the correct handler.
type storageDispatcher struct {
	handlers map[storageMethodKey]HandlerFunc
}

// newStorageDispatcher creates an empty dispatcher.
func newStorageDispatcher() *storageDispatcher {
	return &storageDispatcher{
		handlers: make(map[storageMethodKey]HandlerFunc),
	}
}

// register adds a handler for the given method+entity pair.
func (d *storageDispatcher) register(method, entity string, fn HandlerFunc) {
	d.handlers[storageMethodKey{method: method, entity: entity}] = fn
}

// methodEntityPairs returns every registered (method, entity) pair sorted
// deterministically by method then entity.
func (d *storageDispatcher) methodEntityPairs() [][2]string {
	pairs := make([][2]string, 0, len(d.handlers))
	for key := range d.handlers {
		pairs = append(pairs, [2]string{key.method, key.entity})
	}
	sort.Slice(pairs, func(i, j int) bool {
		if pairs[i][0] != pairs[j][0] {
			return pairs[i][0] < pairs[j][0]
		}
		return pairs[i][1] < pairs[j][1]
	})
	return pairs
}

// methodNames returns the sorted, deduplicated protocol method names
// registered across all entities.
func (d *storageDispatcher) methodNames() []string {
	seen := make(map[string]bool, len(d.handlers))
	for key := range d.handlers {
		seen[key.method] = true
	}

	methods := make([]string, 0, len(seen))
	for method := range seen {
		methods = append(methods, method)
	}
	sort.Strings(methods)
	return methods
}

// storageEntityRequest is the envelope parsed from incoming params to extract
// the entity name before dispatching to the entity-specific handler. The full
// params (including entity) are forwarded to the handler.
type storageEntityRequest struct {
	Entity string `json:"entity"`
}

func isStorageReadMethod(method string) bool {
	return readverb.IsRead(method) || method == "check_cycle"
}

// handlerFor returns a top-level HandlerFunc for the given protocol method.
// The returned handler extracts the entity from params and dispatches to the
// registered entity handler.
func (d *storageDispatcher) handlerFor(method string) HandlerFunc {
	return func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		fn, err := d.lookup(method, params)
		if err != nil {
			return nil, err
		}
		if isStorageReadMethod(method) {
			ctx = storeinit.WithReadSnapshot(ctx)
		} else {
			ctx = storeinit.WithStoreMutation(ctx)
		}
		return fn(ctx, params)
	}
}

func (d *storageDispatcher) lookup(method string, params json.RawMessage) (HandlerFunc, error) {
	var envelope storageEntityRequest
	if err := json.Unmarshal(params, &envelope); err != nil {
		return nil, &ProtocolError{
			Code:    "INVALID_PARAMS",
			Message: fmt.Sprintf("failed to parse storage request envelope: %v", err),
		}
	}
	if envelope.Entity == "" {
		return nil, &ProtocolError{
			Code:    "INVALID_PARAMS",
			Message: "missing required field: entity",
		}
	}

	key := storageMethodKey{method: method, entity: envelope.Entity}
	fn, ok := d.handlers[key]
	if !ok {
		return nil, &ProtocolError{
			Code:    "NOT_FOUND",
			Message: fmt.Sprintf("no storage handler for %s/%s", method, envelope.Entity),
		}
	}

	return fn, nil
}

// registerBuiltinHandlers registers every built-in storage entity handler on d.
// Invariant: register* functions must only build closures and must never call
// the store at registration time. This function is also invoked with a nil
// store purely to enumerate the registered (method, entity) catalog.
func registerBuiltinHandlers(d *storageDispatcher, store storage.Store) {
	registerProjectHandlers(d, store)
	registerWorkspaceHandlers(d, store)
	registerReleaseHandlers(d, store)
	registerDependencyHandlers(d, store)
	registerAppendOnlyHandlers(d, store)
	registerWorkSessionHandlers(d, store)
}

func builtinStorageMethodNames() []string {
	d := newStorageDispatcher()
	registerBuiltinHandlers(d, nil)
	return d.methodNames()
}

// AllStorageMethods returns all built-in (method, entity) pairs derived from
// the dispatcher registrations. The dispatcher is the single source of truth.
func AllStorageMethods() [][2]string {
	d := newStorageDispatcher()
	registerBuiltinHandlers(d, nil)
	return d.methodEntityPairs()
}

// RegisterBuiltinStorage registers storage protocol handlers on the given
// EmbeddedTransport, backed by the provided storage.Store. This makes all
// storage entity operations accessible via protocol requests to
// component="storage" with the derived built-in storage method catalog.
//
// Each entity group is registered in its own sub-file for organization.
func RegisterBuiltinStorage(transport *EmbeddedTransport, store storage.Store) error {
	return RegisterBuiltinStorageOnRegistrar(transport, store)
}

// StorageRegistrar is the minimal interface satisfied by both EmbeddedTransport
// (for the embedded in-process path) and the pluginserver Registry (for the
// stdio subprocess path). Callers can pass either.
type StorageRegistrar interface {
	// RegisterHandler registers a handler for (component, method). Returns an
	// error only if the registrar itself rejects the registration; handlers
	// registered on the embedded transport always succeed so the embedded path
	// returns nil unconditionally.
	RegisterHandler(component, method string, fn HandlerFunc) error
}

// RegisterBuiltinStorageOnRegistrar is the transport-agnostic version of
// RegisterBuiltinStorage. It accepts any StorageRegistrar (EmbeddedTransport
// or a pluginserver.Registry adapter) and registers all storage entity handlers.
// This is the preferred call site for new callers; RegisterBuiltinStorage is
// kept for backward-compat with existing tests.
func RegisterBuiltinStorageOnRegistrar(reg StorageRegistrar, store storage.Store) error {
	d := newStorageDispatcher()
	registerBuiltinHandlers(d, store)

	// Register a top-level handler per protocol method. The dispatcher
	// extracts the entity from params and routes to the correct entity handler
	// by (method, entity) tuple.
	for _, method := range builtinStorageMethodNames() {
		if err := reg.RegisterHandler("storage", method, d.handlerFor(method)); err != nil {
			return err
		}
	}
	// Register the neutral, entity-less readiness method separately from the
	// (method, entity) dispatcher: readiness names no entity, so it cannot be
	// routed through handlerFor (which requires an entity field). This is what
	// the host boot probe calls in place of an entity-named list.
	if err := reg.RegisterHandler("storage", StorageMethodPing, pingHandler(store)); err != nil {
		return err
	}
	return nil
}
