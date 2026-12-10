package transport

import (
	"context"
	"encoding/json"
)

// Dispatcher is implemented by plugin binaries to route requests to component
// handlers. The host transport sends Requests via the transport mechanism
// defined outside this package and never implements Dispatcher itself. The
// requestID is passed through so handlers that wish to emit asynchronous
// Progress messages can correlate them with the originating request.
type Dispatcher interface {
	HandleRequest(ctx context.Context, requestID, component, method string, params json.RawMessage) (json.RawMessage, error)
}

// ShutdownDispatcher is an optional extension of Dispatcher. A plugin binary
// whose dispatcher implements it receives a HandleShutdown call when the host
// sends a shutdown envelope, giving the plugin a hook to free resources
// before the serve loop exits. Dispatchers that do not implement it are shut
// down by the serve loop returning directly.
type ShutdownDispatcher interface {
	Dispatcher
	HandleShutdown(ctx context.Context) error
}
