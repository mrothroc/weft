package plugin

import "wefthq.dev/weft/internal/process"

// RegisterBuiltinGates registers the gate protocol handler on the given
// EmbeddedTransport, backed by the provided GateRegistry. This makes all
// built-in gates (design/structural, code/static, plan/completeness,
// plan/design-coverage) accessible via protocol requests to
// component="gates", method="evaluate".
func RegisterBuiltinGates(transport *EmbeddedTransport, registry *process.GateRegistry) error {
	handler := NewGateHandler(registry)
	return transport.RegisterHandler("gates", "evaluate", handler)
}
