package transport

import "testing"

func TestProtocolCodesArePinned(t *testing.T) {
	// These are host<->plugin wire-contract values. They must not change
	// without a coordinated protocol-version bump.
	tests := []struct {
		name      string
		constant  string
		wantValue string
	}{
		{name: "ProtocolCodeNotFound", constant: ProtocolCodeNotFound, wantValue: "NOT_FOUND"},
		{name: "ProtocolCodeConflict", constant: ProtocolCodeConflict, wantValue: "CONFLICT"},
		{name: "ProtocolCodeInvalid", constant: ProtocolCodeInvalid, wantValue: "INVALID_PARAMS"},
		{name: "ProtocolCodeUnauthorized", constant: ProtocolCodeUnauthorized, wantValue: "UNAUTHORIZED"},
		{name: "ProtocolCodeForbidden", constant: ProtocolCodeForbidden, wantValue: "FORBIDDEN"},
		{name: "ProtocolCodeInternal", constant: ProtocolCodeInternal, wantValue: "INTERNAL_ERROR"},
		{name: "ProtocolCodePluginCrashed", constant: ProtocolCodePluginCrashed, wantValue: "PLUGIN_CRASHED"},
		{name: "ProtocolCodeTimeout", constant: ProtocolCodeTimeout, wantValue: "TIMEOUT"},
		{name: "ProtocolCodeInvalidMessage", constant: ProtocolCodeInvalidMessage, wantValue: "INVALID_MESSAGE"},
		{name: "ProtocolCodeFrameTooLarge", constant: ProtocolCodeFrameTooLarge, wantValue: "FRAME_TOO_LARGE"},
		{name: "ProtocolCodeInvalidRequest", constant: ProtocolCodeInvalidRequest, wantValue: "INVALID_REQUEST"},
		{name: "ProtocolCodeInternalFallback", constant: ProtocolCodeInternalFallback, wantValue: "INTERNAL"},
	}

	for _, tt := range tests {
		if tt.constant != tt.wantValue {
			t.Errorf("%s drifted: got %q want %q", tt.name, tt.constant, tt.wantValue)
		}
	}
}
