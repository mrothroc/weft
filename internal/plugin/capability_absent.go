package plugin

// MissingCapability is a typed refusal shared by component routing and host
// metadata admission. Its details survive the existing MCP protocol envelope.
// The wrapper preserves the router's established human-readable error text.
func MissingCapability(name, message string) error {
	return &missingCapabilityError{protocol: &ProtocolError{Code: "CAPABILITY_UNAVAILABLE", Message: message, Details: map[string]any{"missing_capability": name}}}
}

type missingCapabilityError struct{ protocol *ProtocolError }

func (e *missingCapabilityError) Error() string { return e.protocol.Message }
func (e *missingCapabilityError) Unwrap() error { return e.protocol }
