package pluginserver

import (
	"errors"
	"fmt"
	"reflect"
	"testing"

	"wefthq.dev/weft/core/plugin/transport"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
)

// TestBridgeError_DetailsSurviveBridge pins the R3 B1 contract: the bridge
// between weftlocal.Plugin handler errors and the transport layer must pass
// the structured *transport.ProtocolError through INTACT — including the
// Details map. The pre-alias bridge rebuilt the error field-by-field
// ({Code, Message} only), which silently dropped Details; after the
// 'type ProtocolError = transport.ProtocolError' alias, bridgeError returns
// the matched error itself, so every field survives by construction.
func TestBridgeError_DetailsSurviveBridge(t *testing.T) {
	t.Parallel()
	details := map[string]any{
		"retryable": true,
		"entity":    "task",
		"hint":      "claim the task first",
	}
	src := &weftlocal.ProtocolError{
		Code:    "FAILED_PRECONDITION",
		Message: "task is not claimed",
		Details: details,
	}

	bridged := bridgeError(src)

	var pe *transport.ProtocolError
	if !errors.As(bridged, &pe) {
		t.Fatalf("bridged error is not a *transport.ProtocolError: %T", bridged)
	}
	if pe.Code != "FAILED_PRECONDITION" || pe.Message != "task is not claimed" {
		t.Fatalf("bridged error lost code/message: %+v", pe)
	}
	if !reflect.DeepEqual(pe.Details, details) {
		t.Fatalf("bridged error lost Details:\n got: %#v\nwant: %#v", pe.Details, details)
	}
}

// TestBridgeError_WrappedProtocolErrorUnwraps verifies the bridge surfaces a
// ProtocolError wrapped inside a plain error chain (the errors.As path) so
// the transport layer serializes the structured form, not an opaque string.
func TestBridgeError_WrappedProtocolErrorUnwraps(t *testing.T) {
	t.Parallel()
	inner := &weftlocal.ProtocolError{
		Code:    "NOT_FOUND",
		Message: "task not found",
		Details: map[string]any{"task_id": "t-1"},
	}
	wrapped := fmt.Errorf("handle request: %w", inner)

	bridged := bridgeError(wrapped)

	pe, ok := bridged.(*transport.ProtocolError)
	if !ok {
		t.Fatalf("bridged error is not the unwrapped *transport.ProtocolError: %T", bridged)
	}
	if pe != inner {
		t.Fatalf("bridge must return the matched ProtocolError instance (Details preserved by identity); got a different value: %+v", pe)
	}
}

// TestBridgeError_PlainErrorPassesThrough verifies non-protocol errors are
// returned unchanged so the transport layer applies its own INTERNAL mapping.
func TestBridgeError_PlainErrorPassesThrough(t *testing.T) {
	t.Parallel()
	plain := errors.New("boom")
	if got := bridgeError(plain); got != plain {
		t.Fatalf("plain error must pass through unchanged; got %v", got)
	}
}
