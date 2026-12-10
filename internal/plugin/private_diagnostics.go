package plugin

import (
	"context"
)

type privateDiagnosticsKey struct{}

const privateProgressNotice = "plugin operation in progress"

// WithPrivateDiagnostics selects private diagnostic delivery for a request.
// Install before routing or sending. Provider free-form progress never reaches
// an inherited callback; the transport also latches the policy for late output.
func WithPrivateDiagnostics(ctx context.Context) context.Context {
	inherited := ProgressFromContext(ctx)
	ctx = WithProgress(ctx, func(string) {
		if inherited != nil {
			inherited(privateProgressNotice)
		}
	})
	return context.WithValue(ctx, privateDiagnosticsKey{}, true)
}

func hasPrivateDiagnostics(ctx context.Context) bool {
	private, _ := ctx.Value(privateDiagnosticsKey{}).(bool)
	return private
}

// EnablePrivateDiagnostics latches the policy before an explicitly managed
// startup/handshake. It lasts for this instance, including later ordinary calls.
func (t *StdioTransport) EnablePrivateDiagnostics() {
	t.mu.Lock()
	t.privateDiagnostics = true
	t.discardDiagnosticStreamsLocked()
	t.mu.Unlock()
}

// EnablePrivateDiagnostics also protects lazy and replacement startup, whose
// stderr may precede the first call to the underlying transport's Send.
func (rt *RecoverableTransport) EnablePrivateDiagnostics() {
	rt.mu.Lock()
	rt.privateDiagnostics = true
	if rt.transport != nil {
		rt.transport.EnablePrivateDiagnostics()
	}
	rt.mu.Unlock()
}

func refusePrivateHTTP(ctx context.Context) error {
	if !hasPrivateDiagnostics(ctx) {
		return nil
	}
	return &ProtocolError{Code: ProtocolCodeForbidden, Message: "private diagnostics require stdio transport", Details: map[string]any{"error_kind": "private_diagnostics_transport_unsupported"}}
}
