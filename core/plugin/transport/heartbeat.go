package transport

import "time"

const (
	// MethodPing is the JSON-RPC method name for the heartbeat ping. Hosts and
	// plugins route this method under the conventional component name "plugin"
	// (i.e. Request{Component: "plugin", Method: MethodPing}). The "plugin"
	// component is reserved for transport-level methods (ping, shutdown, etc.)
	// and is not a user-defined plugin component.
	MethodPing          = "plugin.ping"
	DefaultPingInterval = 10 * time.Second
	DefaultPingTimeout  = 5 * time.Second
)

// PingRequest is the empty ping payload.
type PingRequest struct{}

// PingResponse is the ping response payload with an RFC3339Nano UTC timestamp
// formatted by the plugin.
type PingResponse struct {
	Timestamp string `json:"timestamp"`
}

// NewPingResponse returns a ping response for now.
func NewPingResponse(now time.Time) PingResponse {
	// timefmt-format-allow: wire ping payload, parsed back to time.Time by the reader; never a lexically ordered SQLite column
	return PingResponse{Timestamp: now.UTC().Format(time.RFC3339Nano)}
}
