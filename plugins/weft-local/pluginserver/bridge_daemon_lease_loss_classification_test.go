package pluginserver

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

type leaseLostCodeError struct{ code int }

func (e *leaseLostCodeError) Error() string { return fmt.Sprintf("store fault (%d)", e.code) }
func (e *leaseLostCodeError) Code() int     { return e.code }

// TestLeaseLostStoreFailureClassification pins the single loss-path
// classification owner. A transient store failure must never reach the
// catch-all INTERNAL; only an unclassifiable failure may.
func TestLeaseLostStoreFailureClassification(t *testing.T) {
	opaque := errors.New("opaque store failure")
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"deadline", context.DeadlineExceeded, daemonproto.CodeLossReportUnavailable},
		{"canceled", context.Canceled, daemonproto.CodeLossReportUnavailable},
		{"sqlite-busy", &leaseLostCodeError{5}, daemonproto.CodeLossReportUnavailable},
		{"sqlite-locked", &leaseLostCodeError{6}, daemonproto.CodeLossReportUnavailable},
		{"sqlite-busy-snapshot", &leaseLostCodeError{261}, daemonproto.CodeLossReportUnavailable},
		{"hold-fence", storage.ErrProcessHoldFence, transport.ProtocolCodeConflict},
		{"hold-conflict", storage.ErrProcessHoldConflict, transport.ProtocolCodeConflict},
		{"session-conflict", model.ErrConflict, transport.ProtocolCodeConflict},
		{"session-forbidden", model.ErrForbidden, transport.ProtocolCodeForbidden},
		{"unknown-execution", errLeaseLostUnknownExecution, transport.ProtocolCodeNotFound},
		{"opaque", opaque, transport.ProtocolCodeInternalFallback},
	} {
		t.Run(tc.name, func(t *testing.T) {
			selected := leaseLostFailure(t.Context(), tc.err)
			var wire *transport.ProtocolError
			if !errors.As(selected, &wire) || wire == nil {
				t.Fatalf("classification returned %T, want *transport.ProtocolError", selected)
			}
			if wire.Code != tc.want {
				t.Fatalf("classified code=%q want %q", wire.Code, tc.want)
			}
			if !errors.Is(selected, tc.err) {
				t.Fatalf("classification dropped the provider cause %v", tc.err)
			}
		})
	}
}
