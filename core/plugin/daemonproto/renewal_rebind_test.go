package daemonproto

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
)

func TestRenewalRebindEmptyTaskCorrelatesOnGrantAndRun(t *testing.T) {
	lease := executor.LeaseRef{Token: "private-grant", Generation: "1"}
	run := executor.RunBinding{RunID: "run", Attempt: 2, DispatchedAt: time.Unix(1700000000, 0).UTC(), Placement: "pool", Lease: lease}
	client := executor.LeaseBinding{Run: run, ExecutionID: "execution", TaskID: "subject", Lease: lease}
	server := client
	server.TaskID = ""
	wire := RenewalTransientError(&executor.RenewalTransientError{Binding: server, Category: "store_busy", Phase: "renewal_rebind"})
	decoded := DecodeRenewalError(executor.WithLeaseBinding(t.Context(), client), wire)
	if errors.Is(decoded, executor.ErrLeaseLost) {
		t.Fatalf("taskless rebind transient correlated on execution, grant and run became lease loss: %v", decoded)
	}
	var transient *executor.RenewalTransientError
	if !errors.As(decoded, &transient) {
		t.Fatalf("taskless rebind transient was not classified: %v", decoded)
	}
	if !transient.RenewalTransientBinding().Equal(client) {
		t.Fatalf("rebind transient lost the client's complete binding: %+v", transient.Binding)
	}
}

func TestRenewalEmptyTaskOutsideRebindIsLoss(t *testing.T) {
	lease := executor.LeaseRef{Token: "private-grant", Generation: "1"}
	client := executor.LeaseBinding{ExecutionID: "execution", TaskID: "subject", Lease: lease}
	server := client
	server.TaskID = ""
	for _, phase := range []string{"renewal_update", "authority_read", "task_owner_read"} {
		t.Run(phase, func(t *testing.T) {
			wire := RenewalTransientError(&executor.RenewalTransientError{Binding: server, Category: "store_busy", Phase: phase})
			if decoded := DecodeRenewalError(executor.WithLeaseBinding(t.Context(), client), wire); !errors.Is(decoded, executor.ErrLeaseLost) {
				t.Fatalf("taskless %s transient authorized retry: %v", phase, decoded)
			}
		})
	}
}

func TestRenewalRebindGrantMismatchIsLoss(t *testing.T) {
	lease := executor.LeaseRef{Token: "private-grant", Generation: "1"}
	client := executor.LeaseBinding{ExecutionID: "execution", TaskID: "subject", Lease: lease}
	for _, fault := range []string{"token", "generation"} {
		t.Run(fault, func(t *testing.T) {
			server := client
			server.TaskID = ""
			wire := RenewalTransientError(&executor.RenewalTransientError{Binding: server, Category: "store_busy", Phase: "renewal_rebind"})
			switch fault {
			case "token":
				wire.Details["lease"] = executor.LeaseRef{Token: "other", Generation: lease.Generation}
			case "generation":
				wire.Details["lease"] = executor.LeaseRef{Token: lease.Token, Generation: "2"}
			}
			if decoded := DecodeRenewalError(executor.WithLeaseBinding(t.Context(), client), wire); !errors.Is(decoded, executor.ErrLeaseLost) {
				t.Fatalf("rebind transient with mismatched %s authorized retry: %v", fault, decoded)
			}
		})
	}
}

func TestRenewalErrorKeyBearingFraming(t *testing.T) {
	run := promotedLeaseFixture().Run
	run.ProviderAdmissionKey = "accepted-key"
	binding := executor.LeaseBinding{Run: run, ExecutionID: "execution", TaskID: "task", Lease: run.Lease}
	ctx := executor.WithLeaseBinding(context.Background(), binding)
	wire := RenewalTransientError(&executor.RenewalTransientError{Binding: binding, Category: "store_busy", Phase: "authority_read"})
	raw, err := json.Marshal(wire.Details)
	if err != nil {
		t.Fatal(err)
	}
	var fields renewalTransientWire
	if err = DecodeParams(raw, &fields, "renewal transient"); err != nil || fields.RunContractVersion != 2 {
		t.Fatal("transient echo framing", err)
	}
	if got := DecodeRenewalError(ctx, wire); !executor.IsRenewalTransient(got, binding) {
		t.Fatal("transient round trip refused", got)
	}
	wire.Details["run_contract_version"] = 1
	if got := DecodeRenewalError(ctx, wire); !errors.Is(got, executor.ErrLeaseLost) || executor.IsRenewalTransient(got, binding) {
		t.Fatal("malformed v1 transient became retry authority", got)
	}
	// Correlated losses carry only the exact lease, not a run_binding frame.
	loss := executor.LeaseLoss{Reason: executor.LeaseLossExpired, ExecutionID: binding.ExecutionID, TaskID: binding.TaskID, Lease: binding.Lease, ObservedAt: time.Now().UTC()}
	if got := DecodeLeaseLossError(ctx, LeaseLossError(loss)); !errors.Is(got, executor.ErrLeaseLost) {
		t.Fatal("lease loss round trip changed", got)
	}
}
