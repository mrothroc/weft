package plugin

// EntityRequest is the standard envelope for storage component requests.
// The entity field maps to the plugin storage endpoint/entity name.
type EntityRequest struct {
	Entity string `json:"entity"`
	ID     string `json:"id,omitempty"`
	Filter any    `json:"filter,omitempty"`
	Body   any    `json:"body,omitempty"`
}

// StorageMethodPing is the neutral readiness method on the storage component.
// A storage provider serves it to confirm its backing store can be opened /
// reached, WITHOUT the caller naming any plugin-owned entity. It is the
// entity-neutral primitive the host boot probe uses in place of an entity-named
// list (see internal/app.probeStorageReadiness).
//
// It is namespaced under component="storage" and is distinct from the
// transport-liveness ping on component="plugin" used by the heartbeat
// dispatcher. The storage probe surfaces a broken or incompatible existing
// store, and weft-local can acknowledge an admitted absent read without opening
// SQLite. A provider that does not register this
// method returns a NOT_FOUND protocol error; callers must treat that as
// "readiness not declared" (graceful degradation), not as a store failure.
const StorageMethodPing = "ping"

// StorageReadinessRequest is the request envelope for StorageMethodPing. It
// deliberately carries no fields: storage readiness names no entity.
type StorageReadinessRequest struct{}

// StorageReadinessUnsupportedCode is the (non-canonical) ProtocolError.Code a
// storage provider returns when it gates incoming methods against a fixed
// catalog and the requested method is not in it — e.g. a remote/cloud storage
// backend that does not implement the neutral readiness method. It sits
// alongside the canonical NOT_FOUND code, which an in-process provider returns
// when no handler is registered for the (component, method) pair.
//
// The host boot probe treats BOTH signals identically: "this provider does not
// serve readiness", which is graceful-degradation territory (skip the probe),
// NOT evidence that the backing store is broken. Only a provider that actually
// executes the readiness check and reports a store failure fails boot closed.
const StorageReadinessUnsupportedCode = "UNSUPPORTED_METHOD"
