package daemoncontract_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	gomcp "github.com/mark3labs/mcp-go/mcp"

	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/worker/consumerliveness"
	"wefthq.dev/weft/plugins/weft-local/pluginserver/internal/servertest"
)

// TestWorkerLivenessRead_RealPathLiveThenStaleThenDeregistered is the end-to-end
// acceptance test for the PUBLIC read: it wires the host's worker liveness action to the REAL plugin over the harness's stdio transport,
// so the pulse travels register -> store -> worker_liveness -> the host's
// staleness policy, with no fake client anywhere.
//
// It pins the three cases the AC names, and it separates the two ways a pulse
// ends: an UNCLEAN exit (no worker_deregister) keeps reading `live` until the
// injected threshold passes and then reads `stale` with the SAME worker id, while
// a CLEAN shutdown (worker_deregister) reads `absent` at once. The threshold is
// 50ms with a test clock advanced from the report's own last_seen, so nothing
// sleeps and nothing races the wall clock.
func TestWorkerLivenessRead_RealPathLiveThenStaleThenDeregistered(t *testing.T) {
	t.Parallel()
	h := servertest.NewWorkerHarness(t)
	const workerID = "worker-liveness-read"

	// The test clock. It starts at wall time only so the first read is a
	// plausible instant; every assertion below re-anchors it to the pulse the
	// report itself named, so no case depends on how long the harness took.
	now := time.Now().UTC()
	clock := func() time.Time { return now }

	// The invoke is the host's real daemon-component call, routed through the
	// same stdio request path the other bridge tests use: the read's provider is
	// protocol-backed, not a double.
	invoke := func(_ context.Context, method string, params json.RawMessage) (json.RawMessage, error) {
		var p daemonproto.WorkerLivenessParams
		if len(params) > 0 {
			if err := json.Unmarshal(params, &p); err != nil {
				return nil, err
			}
		}
		resp := h.Call(method, p)
		if resp.Error != nil {
			return nil, resp.Error
		}
		return resp.Result, nil
	}

	reader := consumerliveness.NewReader(h.Root, consumerliveness.NewProtocolClient(invoke, func() string { return "weft-local" }),
		consumerliveness.Policy{StaleAfter: 50 * time.Millisecond, Now: clock}, nil)

	tool := mcp.NewWorkerToolWithDeps(nil, mcp.DaemonToolDeps{}, reader)
	read := func() consumerliveness.Report {
		t.Helper()
		req := gomcp.CallToolRequest{}
		req.Params.Arguments = map[string]any{"action": "liveness"}
		result, err := tool.Handle(t.Context(), req)
		if err != nil || result.IsError {
			t.Fatalf("worker liveness: %+v, %v", result, err)
		}
		var report consumerliveness.Report
		if err := json.Unmarshal([]byte(result.Content[0].(gomcp.TextContent).Text), &report); err != nil {
			t.Fatal(err)
		}
		return report
	}
	register := func() {
		t.Helper()
		if resp := h.Call("worker_register", hostRegisterParams{Identity: coreworker.WorkerIdentity{Engines: []string{"codex", "engine"},
			WorkerID: workerID,
			Labels:   map[string]string{coreworker.ProjectRootLabel: h.Root},
		}}); resp.Error != nil {
			t.Fatalf("worker_register = %+v, want success", resp.Error)
		}
	}
	heartbeat := func() {
		t.Helper()
		if resp := h.Call("worker_heartbeat", nil); resp.Error != nil {
			t.Fatalf("worker_heartbeat = %+v, want success", resp.Error)
		}
	}

	// UNCLEAN EXIT setup: register + heartbeat, then never send
	// worker_deregister (a crash cannot). Registration alone already pulses; the
	// heartbeat makes the pulse time explicit.
	register()
	heartbeat()

	pulse := read()
	if pulse.LastSeen == nil {
		t.Fatalf("read after register+heartbeat has no last_seen: %+v", pulse)
	}
	if pulse.WorkerID != workerID {
		t.Fatalf("worker_id = %q, want the registered %q", pulse.WorkerID, workerID)
	}
	lastSeen := *pulse.LastSeen

	// Rest the injected clock on the pulse so age is exactly zero: the read is
	// live regardless of how long the harness took to get here.
	now = lastSeen
	live := read()
	if live.State != consumerliveness.StateLive {
		t.Fatalf("state at age 0 = %q, want %q", live.State, consumerliveness.StateLive)
	}
	if !live.DispatchAdmitted {
		t.Errorf("dispatch_admitted = false for a live pulse; the redispatch gate admits it")
	}
	if live.WorkerID != workerID {
		t.Errorf("live worker_id = %q, want %q", live.WorkerID, workerID)
	}

	// Advance just past the injected threshold, measured from the pulse the
	// report named. No deregister has happened: only the threshold can clear it.
	now = lastSeen.Add(50*time.Millisecond + time.Nanosecond)
	stale := read()
	if stale.State != consumerliveness.StateStale {
		t.Fatalf("state past the threshold = %q, want %q (an unclean exit must age out)", stale.State, consumerliveness.StateStale)
	}
	if stale.DispatchAdmitted {
		t.Errorf("dispatch_admitted = true for a stale pulse; the redispatch gate refuses it")
	}
	if stale.WorkerID != workerID {
		t.Errorf("stale worker_id = %q, want the unchanged %q", stale.WorkerID, workerID)
	}

	// CLEAN EXIT: a fresh pulse, then worker_deregister. The read must go absent
	// immediately, without waiting out the threshold.
	register()
	if dr := h.Call("worker_deregister", nil); dr.Error != nil {
		t.Fatalf("worker_deregister = %+v, want success", dr.Error)
	}
	absent := read()
	if absent.State != consumerliveness.StateAbsent {
		t.Fatalf("state after a clean deregister = %q, want %q", absent.State, consumerliveness.StateAbsent)
	}
	if absent.WorkerID != "" {
		t.Errorf("absent worker_id = %q, want empty (no row was read)", absent.WorkerID)
	}
	if absent.DispatchAdmitted {
		t.Errorf("dispatch_admitted = true after a clean deregister; the redispatch gate refuses it")
	}
}
