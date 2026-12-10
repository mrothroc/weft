package worker

import (
	"context"
	"testing"
	"wefthq.dev/weft/core/executor"
)

func TestLeaseHandleUsesSingleOutcomeOwner(t *testing.T) {
	parent, cancel := context.WithCancel(context.Background())
	binding := executor.LeaseBinding{ExecutionID: "owner", TaskID: "owner", Lease: executor.LeaseRef{Token: "captured", Generation: "generation"}}
	handle := newLeaseHandle(parent, binding, nil, nil)
	defer handle.Retire()
	lease := executor.TaskLease{Run: fixtureRun(binding.Lease.Token, binding.Lease.Generation), TaskID: binding.TaskID, ExecutionID: binding.ExecutionID, LeaseToken: binding.Lease.Token, LeaseGeneration: binding.Lease.Generation}
	finalizer := executor.NewRunFinalizer(handle.Context(), executor.RunFinalizerConfig{Lease: lease, Admission: handle})
	if handle.TerminalOutcomeLatch() != finalizer.TerminalOutcomeLatch() || executor.TerminalOutcomeLatchFromContext(handle.Context()) != handle.TerminalOutcomeLatch() {
		t.Fatal("lease acquired a second outcome owner")
	}
	cancel()
	_ = handle.LossError()
	if handle.TerminalOutcomeLatch() != finalizer.TerminalOutcomeLatch() {
		t.Fatal("cancellation reconstructed outcome owner")
	}
	other := newLeaseHandle(context.Background(), binding, nil, nil)
	defer other.Retire()
	mismatched := executor.NewRunFinalizer(handle.Context(), executor.RunFinalizerConfig{Lease: lease, Admission: other})
	if mismatched.Check(context.Background(), nil) == nil {
		t.Fatal("mismatched owners admitted effects")
	}
	foreign := executor.WithLeaseBinding(handle.Context(), executor.LeaseBinding{TaskID: "foreign"})
	mismatched = executor.NewRunFinalizer(foreign, executor.RunFinalizerConfig{Lease: lease, Admission: handle})
	if mismatched.Check(context.Background(), nil) == nil {
		t.Fatal("mismatched binding admitted effects")
	}
}
