package cli

import (
	"context"
	"errors"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/worker"
)

func TestPluginRenewalTransientWireDecodesWithoutLeaseLoss(t *testing.T) {
	binding := executor.LeaseBinding{ExecutionID: "renewal-execution", TaskID: "renewal-subject", Lease: executor.LeaseRef{Token: "renewal-private-grant", Generation: "1"}}
	ctx := executor.WithLeaseBinding(t.Context(), binding)
	leaser, _, _ := newPluginWorkerBackend(nil)
	renewer, ok := leaser.(worker.LeaseRenewer)
	if !ok {
		t.Fatalf("factory backend lost renewal capability: %T", leaser)
	}
	backend, ok := leaser.(*pluginWorkerBackend)
	if !ok {
		t.Fatalf("test route injection requires pluginWorkerBackend: %T", leaser)
	}
	backend.routeFn = func(_ context.Context, method string, _ any, _ any) error {
		if method != daemonproto.MethodWorkerRenew {
			t.Errorf("unexpected operation: %s", method)
		}
		return &transport.ProtocolError{Code: "RENEWAL_TRANSIENT", Message: "renewal attempt temporarily unavailable", Details: map[string]any{"execution_id": binding.ExecutionID, "task_id": binding.TaskID, "lease": binding.Lease, "category": "store_busy", "phase": "authority_read"}}
	}
	_, err := renewer.RenewLease(ctx, binding.Lease)
	if err == nil {
		t.Fatal("transient attempt manufactured renewal success")
	}
	if errors.Is(err, executor.ErrLeaseLost) {
		t.Errorf("transient wire response decoded as LEASE_LOST: %v", err)
	}
	var category interface{ RenewalTransientCategory() string }
	if !errors.As(err, &category) || category.RenewalTransientCategory() != "store_busy" {
		t.Errorf("transient wire response did not decode to the neutral retry classification: %v", err)
	}
}

func TestPluginRenewalMalformedTransientWireIsNotRetryable(t *testing.T) {
	binding := executor.LeaseBinding{ExecutionID: "renewal-execution", TaskID: "renewal-subject", Lease: executor.LeaseRef{Token: "renewal-private-grant", Generation: "1"}}
	for _, fault := range []string{"missing_binding", "wrong_generation", "unknown_category"} {
		t.Run(fault, func(t *testing.T) {
			details := map[string]any{"execution_id": binding.ExecutionID, "task_id": binding.TaskID, "lease": binding.Lease, "category": "store_busy", "phase": "authority_read"}
			switch fault {
			case "missing_binding":
				delete(details, "lease")
			case "wrong_generation":
				details["lease"] = executor.LeaseRef{Token: binding.Lease.Token, Generation: "2"}
			case "unknown_category":
				details["category"] = "permission_denied"
			}
			backend := &pluginWorkerBackend{routeFn: func(context.Context, string, any, any) error {
				return &transport.ProtocolError{Code: "RENEWAL_TRANSIENT", Message: "unusable transient classification", Details: details}
			}}
			_, err := backend.RenewLease(executor.WithLeaseBinding(t.Context(), binding), binding.Lease)
			if err == nil {
				t.Fatal("malformed transient response became successful renewal")
			}
			var category interface{ RenewalTransientCategory() string }
			if errors.As(err, &category) {
				t.Errorf("unusable transient echo became retryable: %s", fault)
			}
		})
	}
}
