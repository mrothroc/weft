package cli

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"wefthq.dev/weft/internal/plugin"
)

func TestCLIErrorsAsTypedNilIsNoMatch(t *testing.T) {
	var typedNilWorkspace *WorkerWorkspaceError
	var typedNilProtocol *plugin.ProtocolError
	for _, tc := range []struct {
		name string
		run  func(t *testing.T)
	}{
		{
			name: "route workspace refusal log",
			run: func(t *testing.T) {
				wrapped := fmt.Errorf("wrapped: %w", typedNilWorkspace)
				backend := &pluginWorkerBackend{routeFn: func(context.Context, string, any, any) error {
					return wrapped
				}}
				err := backend.route(context.Background(), "worker_ack", nil, nil)
				if !errors.Is(err, wrapped) {
					t.Fatalf("typed-nil workspace refusal changed the route error: %v", err)
				}
			},
		},
		{
			name: "map existing workspace refusal",
			run: func(t *testing.T) {
				wrapped := fmt.Errorf("wrapped: %w", typedNilWorkspace)
				err := MapPluginWorkerError(context.Background(), wrapped)
				if !errors.Is(err, wrapped) {
					t.Fatalf("typed-nil existing workspace refusal changed the error: %v", err)
				}
			},
		},
		{
			name: "map protocol refusal kind",
			run: func(t *testing.T) {
				wrapped := fmt.Errorf("wrapped: %w", typedNilProtocol)
				err := MapPluginWorkerError(context.Background(), wrapped)
				if !errors.Is(err, wrapped) {
					t.Fatalf("typed-nil protocol refusal changed the error: %v", err)
				}
			},
		},
		{
			name: "map protocol error code",
			run: func(t *testing.T) {
				wrapped := fmt.Errorf("wrapped: %w", typedNilProtocol)
				err := MapPluginWorkerError(context.Background(), wrapped)
				if !errors.Is(err, wrapped) {
					t.Fatalf("typed-nil protocol error changed the error: %v", err)
				}
			},
		},
	} {
		t.Run(tc.name, tc.run)
	}
}
