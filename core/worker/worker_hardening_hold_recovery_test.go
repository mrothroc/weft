package worker

import (
	"encoding/json"
	"errors"
	"io"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
)

// TestWorkerHardeningHoldRecoveryProxy drives HoldWorkspaceRecovery through the
// hardening proxy: the call reaches the adapter with the bound acquisition and
// the exact reference, reason and locator, so the adapter's real backend
// receives what the worker loop sent. The capstone's backend/proxy parity check
// requires the forwarding method to exist; this pins what it forwards.
var errNotHolder = errors.New("hardening proxy does not implement WorkspaceRecoveryHolder")

func TestWorkerHardeningHoldRecoveryProxy(t *testing.T) {
	read, write := io.Pipe()
	defer func() { _ = read.Close(); _ = write.Close() }() // Owned in-memory control transport.
	client := &hardeningClient{writer: transport.NewWriter(write), pending: make(map[uint64]chan hardeningReply)}
	var holder any = client
	ref := executor.LeaseRef{Token: "hold-proxy-token", Generation: "1"}
	binding := executor.LeaseBinding{ExecutionID: "hold-proxy-execution", TaskID: "hold-proxy-task", Lease: ref}
	done := make(chan error, 1)
	go func() {
		h, ok := holder.(WorkspaceRecoveryHolder)
		if !ok {
			done <- errNotHolder
			return
		}
		done <- h.HoldWorkspaceRecovery(executor.WithLeaseBinding(t.Context(), binding), ref, daemonproto.TmpdirRecoveryHoldReason, "hold-proxy-locator")
	}()
	// The worker loop holds recovery only through this interface (lease_workspace_recovery.go).
	if _, ok := holder.(WorkspaceRecoveryHolder); !ok {
		t.Fatal(errNotHolder)
	}
	raw, err := transport.NewReader(read).ReadFrame()
	if err != nil {
		t.Fatal(err)
	}
	var call hardeningCall
	if err := json.Unmarshal(raw, &call); err != nil {
		t.Fatal(err)
	}
	if call.Method != "HoldWorkspaceRecovery" || call.Binding == nil || !call.Binding.Equal(binding) || len(call.Args) != 3 {
		t.Fatalf("hold proxy call = %+v", call)
	}
	var gotRef executor.LeaseRef
	var reason, locator string
	for i, into := range []any{&gotRef, &reason, &locator} {
		if err := json.Unmarshal(call.Args[i], into); err != nil {
			t.Fatal(err)
		}
	}
	if gotRef != ref || reason != daemonproto.TmpdirRecoveryHoldReason || locator != "hold-proxy-locator" {
		t.Fatalf("hold proxy args = %+v %q %q", gotRef, reason, locator)
	}
	client.mu.Lock()
	reply := client.pending[call.ID]
	client.mu.Unlock()
	reply <- hardeningReply{ID: call.ID}
	if err := hardeningCoreAwait(t, done); err != nil {
		t.Fatal(err)
	}
}
