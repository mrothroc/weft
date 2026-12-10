package mcp

import (
	"context"
	"sort"
	"strings"
	"testing"

	gomcp "github.com/mark3labs/mcp-go/mcp"
)

// This file pins the release §5 decision for the MCP surface: over MCP an AI
// agent DISPATCHES work and OBSERVES workers (enqueue/list/logs/liveness/escalations) but
// NEVER drives worker lifecycle (no start/stop). Giving an agent worker
// start/stop would grant it two powers a human deliberately withheld: creating
// possibly-paid long-running compute, and killing processes a human started in
// their own terminal. These tests are the durable regression guard so a future
// edit cannot silently reintroduce a worker-lifecycle verb onto the MCP surface.

// TestMCPSurface_DaemonDispatchEnqueuesTask proves MCP tasks dispatch enqueues a
// task: it drives the shared DispatchTask seam (the typed adapter over the
// daemon tool's action=enqueue path) and asserts the enqueue actually reached
// the enqueuer. It reuses the captureEnqueuer / newDispatchTestTool helpers
// (daemon_dispatch_test.go) rather than reimplementing the enqueue path.
func TestMCPSurface_DaemonDispatchEnqueuesTask(t *testing.T) {
	cap := &captureEnqueuer{}
	tool := newDispatchTestTool(t, cap)

	out, err := tool.DispatchTask(context.Background(), DispatchParams{
		TaskID:   "surface-dispatch-1",
		Executor: "codex",
		Workflow: "simple-pipeline",
	})
	if err != nil {
		t.Fatalf("MCP dispatch (daemon action=enqueue) returned error: %v", err)
	}
	if !strings.Contains(out, "enqueued") {
		t.Fatalf("MCP dispatch output = %q, want it to report the task was enqueued", out)
	}
	if cap.got == nil {
		t.Fatal("MCP dispatch did not reach the enqueuer: SubmitTask was never called")
	}
	if cap.got.TaskID != "surface-dispatch-1" {
		t.Fatalf("MCP dispatch enqueued TaskID = %q, want surface-dispatch-1", cap.got.TaskID)
	}
}

// TestMCPSurface_NoWorkerLifecycle enumerates the ACTUAL action enums of the
// host MCP worker + daemon tools and asserts the release §5 surface:
//   - the union exposes enqueue + list + logs + liveness + escalations (dispatch + observe), and
//   - NO tool on the surface exposes a worker-lifecycle verb (start/stop).
//
// It reads the enums straight off the real tool Definitions via the existing
// extractEnumFromDef helper (gating_manifest_test.go), so it pins the surface
// that ships, not a hand-copied list.
func TestMCPSurface_NoWorkerLifecycle(t *testing.T) {
	workerEnum := extractEnumFromDef(t, NewWorkerTool().Definition())
	daemonEnum := extractEnumFromDef(t, NewDaemonTool(nil).Definition())

	// Liveness reads a pulse and escalations reads the pending inbox. Both only observe.
	observe := []string{"list", "logs", "liveness", "escalations"}
	if !actionSetsEqual(toActionSet(workerEnum), toActionSet(observe)) {
		t.Fatalf("worker tool action enum = %v, want exactly %v (observe-only)", workerEnum, observe)
	}

	// The full MCP worker/daemon surface is the union of both enums.
	surface := toActionSet(workerEnum)
	for a := range toActionSet(daemonEnum) {
		surface[a] = true
	}

	// Dispatch + observe must be present.
	for _, required := range append([]string{"enqueue"}, observe...) {
		if !surface[required] {
			t.Errorf("MCP worker/daemon surface is missing required action %q; have %v", required, sortedActionKeys(surface))
		}
	}

	// Worker lifecycle must be absent everywhere on the surface. Check
	// case-insensitively so no cased alias slips through, and scope to the
	// worker/daemon tools named in the design §5 surface table.
	for _, tc := range []struct {
		name string
		enum []string
	}{
		{"worker", workerEnum},
		{"daemon", daemonEnum},
	} {
		for _, action := range tc.enum {
			switch strings.ToLower(strings.TrimSpace(action)) {
			case "start", "stop":
				t.Errorf("%s tool exposes worker-lifecycle action %q over MCP; §5 forbids worker start/stop on the MCP surface", tc.name, action)
			}
		}
	}
}

// TestMCPSurface_LifecycleActionsRejectedAtHandler closes the gap that an enum
// check alone leaves open: an MCP client still reaches Handle with any
// caller-provided action string, so the durable guard must prove the REACHABLE
// surface rejects worker lifecycle — not merely that the advertised enum omits
// it. It drives the real worker and daemon tool Handle with start/stop and a
// spread of lifecycle aliases and requires each to come back as an error
// result. If a future edit wires a handler case for any of these (even one not
// added to the enum), this test fails.
func TestMCPSurface_LifecycleActionsRejectedAtHandler(t *testing.T) {
	worker := NewWorkerTool()
	daemon := NewDaemonTool(nil)

	// Exact §5-forbidden verbs plus common aliases a lifecycle handler might use.
	lifecycleActions := []string{
		"start", "stop",
		"worker_start", "worker_stop",
		"start_worker", "stop_worker",
	}

	for _, tc := range []struct {
		name string
		tool Tool
	}{
		{"worker", worker},
		{"daemon", daemon},
	} {
		for _, action := range lifecycleActions {
			var req gomcp.CallToolRequest
			req.Params.Name = tc.name
			req.Params.Arguments = map[string]any{"action": action}

			res, err := tc.tool.Handle(context.Background(), req)
			if err != nil {
				// A transport-level Go error is also a rejection (the action did
				// not execute), which satisfies the guard.
				continue
			}
			if res == nil || !res.IsError {
				t.Errorf("%s tool Handle(action=%q) returned a success result; §5 forbids worker lifecycle over MCP — it must be rejected", tc.name, action)
			}
		}
	}
}

// toActionSet turns an action-enum slice into a set for membership/equality checks.
func toActionSet(actions []string) map[string]bool {
	s := make(map[string]bool, len(actions))
	for _, a := range actions {
		s[a] = true
	}
	return s
}

func actionSetsEqual(a, b map[string]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for k := range a {
		if !b[k] {
			return false
		}
	}
	return true
}

func sortedActionKeys(s map[string]bool) []string {
	keys := make([]string, 0, len(s))
	for k := range s {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
