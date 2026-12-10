package cli

import (
	"context"
	"errors"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	coreworker "wefthq.dev/weft/core/worker"
)

// Only the provider's typed busy refusal becomes the retryable registration
// error, whether it is returned or arrives in a response envelope, and the
// wire refusal stays attached. Every other refusal passes through unchanged.
func TestWorkerRegisterDecodesBusyRefusal(t *testing.T) {
	busy := daemonproto.ErrorWithKind(transport.ProtocolCodeConflict, "registration preparation expired; retry", daemonproto.ErrorKindWorkerBindingBusy)
	for _, tc := range []struct {
		name  string
		cause *transport.ProtocolError
		retry bool
	}{
		{"busy", busy, true},
		{"held", daemonproto.ErrorWithKind(transport.ProtocolCodeConflict, "worker identity change requires draining leases; release and retry", "worker_binding_held"), false},
		{"unavailable", daemonproto.ErrorWithKind(daemonproto.CodeInternal, "cannot establish worker lease release", "worker_binding_unavailable"), false},
		{"conflict_without_kind", daemonproto.Error(transport.ProtocolCodeConflict, "conflict"), false},
	} {
		for _, envelope := range []bool{false, true} {
			name := tc.name + "/returned"
			if envelope {
				name = tc.name + "/envelope"
			}
			t.Run(name, func(t *testing.T) {
				backend := &pluginWorkerBackend{router: progressTestRouter(t, envelope, tc.cause)}
				_, err := backend.Register(context.Background(), coreworker.WorkerIdentity{WorkerID: "worker"})
				var wire *transport.ProtocolError
				if !errors.As(err, &wire) || wire.Code != tc.cause.Code || wire.Message != tc.cause.Message {
					t.Fatalf("registration refusal lost its wire cause: %v", err)
				}
				if got := errors.Is(err, executor.ErrRegistrationBusy); got != tc.retry {
					t.Fatalf("retryable=%t, want %t: %v", got, tc.retry, err)
				}
			})
		}
	}
}
