package daemonproto

import (
	"errors"
	"fmt"
	"testing"

	"wefthq.dev/weft/core/plugin/transport"
)

func TestWorkerRegistrationBusy(t *testing.T) {
	busy := ErrorWithKind(transport.ProtocolCodeConflict, "registration preparation expired; retry", ErrorKindWorkerBindingBusy)
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"busy", busy, true},
		{"wrapped_busy", fmt.Errorf("register: %w", busy), true},
		{"held_needs_operator", ErrorWithKind(transport.ProtocolCodeConflict, "release and retry", "worker_binding_held"), false},
		{"conflict_without_kind", Error(transport.ProtocolCodeConflict, "conflict"), false},
		{"busy_kind_under_other_code", ErrorWithKind(CodeInternal, "internal", ErrorKindWorkerBindingBusy), false},
		{"non_string_kind", &transport.ProtocolError{Code: transport.ProtocolCodeConflict, Details: map[string]any{ErrorKindDetailKey: 7}}, false},
		{"plain_error", errors.New("worker_binding_busy"), false},
		{"nil", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := WorkerRegistrationBusy(tc.err); got != tc.want {
				t.Fatalf("WorkerRegistrationBusy(%v) = %t, want %t", tc.err, got, tc.want)
			}
		})
	}
}
