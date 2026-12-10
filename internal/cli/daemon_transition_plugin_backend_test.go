package cli

import (
	"errors"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/process"
)

// TestPluginTransitionBackend_SatisfiesNeutralInterface is the structural
// guarantee T2 relies on: the host driver implements process.PreconditionRouter
// with no plugins/weft-local types in its signature, so it can be installed on
// the daemon-mode process.Orchestrator with zero domain leakage.
func TestPluginTransitionBackend_SatisfiesNeutralInterface(t *testing.T) {
	b := newPluginTransitionBackend(nil)
	var _ process.PreconditionRouter = b
}

// TestMapPluginTransitionError asserts protocol-coded errors surface as
// descriptive errors (carrying the code) rather than silently denying a
// transition — a precondition surface fault is a genuine error, not a deny.
func TestMapPluginTransitionError(t *testing.T) {
	for _, code := range []string{"UNKNOWN_PRECONDITION", "NOT_FOUND", "INVALID_PARAMS", "INTERNAL"} {
		got := mapPluginTransitionError(&plugin.ProtocolError{Code: code, Message: "detail"})
		if got == nil {
			t.Fatalf("%s mapped to nil error", code)
		}
		if !strings.Contains(got.Error(), code) {
			t.Errorf("error for %s = %q, want it to mention the code", code, got.Error())
		}
	}
}

// TestMapPluginTransitionError_Passthrough asserts non-protocol errors pass
// through unchanged.
func TestMapPluginTransitionError_Passthrough(t *testing.T) {
	custom := errors.New("boom")
	if got := mapPluginTransitionError(custom); !errors.Is(got, custom) {
		t.Fatalf("non-protocol error mutated: %v", got)
	}
}

// TestPluginTransitionBackend_NilRequest asserts a nil route request is a
// programmer error surfaced as an error (not a panic).
func TestPluginTransitionBackend_NilRequest(t *testing.T) {
	b := newPluginTransitionBackend(nil)
	if _, err := b.EvaluatePreconditions(t.Context(), nil); err == nil {
		t.Fatal("expected error for nil request, got nil")
	}
}

func TestMapPluginTransitionErrorProtocolRefusal(t *testing.T) {
	wire := &plugin.ProtocolError{
		Code:    "UNKNOWN_PRECONDITION",
		Message: "unknown rule",
		Details: map[string]any{"next_action": "retry after recovery"},
	}

	err := mapPluginTransitionError(wire)
	t.Run("message", func(t *testing.T) {
		if err == nil || err.Error() != "precondition evaluation failed [UNKNOWN_PRECONDITION]: unknown rule" {
			t.Fatalf("error = %q, want %q", err, "precondition evaluation failed [UNKNOWN_PRECONDITION]: unknown rule")
		}
	})
	t.Run("code_and_details", func(t *testing.T) {
		var refusal *plugin.ProtocolError
		if !errors.As(err, &refusal) {
			t.Fatalf("errors.As(*ProtocolError) = false for %v", err)
		}
		if refusal.Code != "UNKNOWN_PRECONDITION" || refusal.Details["next_action"] != "retry after recovery" {
			t.Errorf("code = %q, next_action = %v", refusal.Code, refusal.Details["next_action"])
		}
	})
}
