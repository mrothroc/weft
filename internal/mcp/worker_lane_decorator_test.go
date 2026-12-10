package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"wefthq.dev/weft/internal/capability"
	"wefthq.dev/weft/internal/worker/runtimeregistry"
)

// newConfiguredLister builds a LocalWorkerLister whose configured executors are
// exactly the given names, backed by a real .weft/daemon.yaml in a temp dir, so
// the lane snapshot path is exercised end to end through daemon.LoadConfig.
func newConfiguredLister(t *testing.T, names ...string) *LocalWorkerLister {
	t.Helper()
	root := t.TempDir()
	var b strings.Builder
	b.WriteString("max_concurrent: 1\nexecutors:\n")
	for _, n := range names {
		fmt.Fprintf(&b, "  - name: %s\n    adapter: %s\n    max_concurrent: 1\n", n, n)
	}
	if err := os.MkdirAll(filepath.Join(root, ".weft"), 0o755); err != nil {
		t.Fatalf("mkdir .weft: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, ".weft", "daemon.yaml"), []byte(b.String()), 0o644); err != nil {
		t.Fatalf("write daemon.yaml: %v", err)
	}
	return NewLocalWorkerListerWithSources(
		root,
		func() ([]runtimeregistry.Entry, error) { return nil, nil },
		nil,
	)
}

// captureTool is a minimal Tool whose Handle records the arguments it received,
// so tests can assert what the worker-lane decorator injected.
type captureTool struct {
	name string
	seen map[string]any
}

func (c *captureTool) Definition() gomcp.Tool { return gomcp.Tool{Name: c.name} }

func (c *captureTool) Handle(_ context.Context, req gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
	c.seen = req.Params.Arguments
	return gomcp.NewToolResultText("{}"), nil
}

type fixedSnapshotter struct{ snap WorkerLaneSnapshot }

func (f fixedSnapshotter) Snapshot(context.Context) WorkerLaneSnapshot { return f.snap }

func callWithArgs(t *testing.T, tool *captureTool, snapshotter workerLaneSnapshotter, args map[string]any) {
	t.Helper()
	handler := wrapToolHandlerWithWorkerLanes(tool, tool.Handle, snapshotter)
	req := gomcp.CallToolRequest{}
	req.Params.Name = tool.name
	req.Params.Arguments = args
	if _, err := handler(context.Background(), req); err != nil {
		t.Fatalf("handler: %v", err)
	}
}

func TestWorkerLaneInject_LiveSnapshotReachesTasksAndReleases(t *testing.T) {
	// Build the snapshot from a real LocalWorkerLister whose configured executors
	// come from daemon.yaml — not a hand-built WorkerLaneSnapshot — to prove
	// production sourcing. The lane hint reflects CONFIGURED executors, so a
	// project declaring codex yields local_engines [codex] even with no worker
	// process running.
	lister := newConfiguredLister(t, "codex")
	snapshotter := NewWorkerLaneSnapshotter(lister, time.Second)
	if snapshotter.Snapshot(context.Background()).Empty() {
		t.Fatal("precondition: configured-executor snapshot should be non-empty")
	}

	for _, name := range []string{"tasks", "releases"} {
		tool := &captureTool{name: name}
		callWithArgs(t, tool, snapshotter, map[string]any{"action": "list"})

		lanes, ok := tool.seen[workerLanesArgKey].(map[string]any)
		if !ok {
			t.Fatalf("%s: expected %s in forwarded arguments, got %#v", name, workerLanesArgKey, tool.seen)
		}
		// In-memory injection stores []string directly; after a JSON round-trip
		// (the production PluginProxyTool path) it becomes []any. Accept []string
		// here since the decorator hands the map to the handler without marshaling.
		engines, ok := lanes["local_engines"].([]string)
		if !ok || len(engines) != 1 || engines[0] != "codex" {
			t.Fatalf("%s: local_engines = %#v, want [codex]", name, lanes["local_engines"])
		}
		// original argument is preserved
		if tool.seen["action"] != "list" {
			t.Fatalf("%s: original action arg lost: %#v", name, tool.seen)
		}
	}
}

func TestWorkerLaneInject_SkippedForOtherTools(t *testing.T) {
	snapshotter := fixedSnapshotter{snap: WorkerLaneSnapshot{RemoteOnline: 3}}
	for _, name := range []string{"daemon", "projects", "designs"} {
		tool := &captureTool{name: name}
		callWithArgs(t, tool, snapshotter, map[string]any{"action": "list"})
		if _, ok := tool.seen[workerLanesArgKey]; ok {
			t.Fatalf("%s: should not receive %s", name, workerLanesArgKey)
		}
	}
}

func TestWorkerLaneInject_EmptySnapshotNoInjection(t *testing.T) {
	snapshotter := fixedSnapshotter{snap: WorkerLaneSnapshot{}}
	tool := &captureTool{name: "tasks"}
	callWithArgs(t, tool, snapshotter, map[string]any{"action": "list"})
	if _, ok := tool.seen[workerLanesArgKey]; ok {
		t.Fatal("empty snapshot should not inject worker lanes")
	}
}

func TestWorkerLaneInject_NilSnapshotterIsPassthrough(t *testing.T) {
	tool := &captureTool{name: "tasks"}
	handler := wrapToolHandlerWithWorkerLanes(tool, tool.Handle, nil)
	req := gomcp.CallToolRequest{}
	req.Params.Name = "tasks"
	req.Params.Arguments = map[string]any{"action": "list"}
	if _, err := handler(context.Background(), req); err != nil {
		t.Fatalf("handler: %v", err)
	}
	if _, ok := tool.seen[workerLanesArgKey]; ok {
		t.Fatal("nil snapshotter should not inject worker lanes")
	}
}

// echoLanesTool reports whether it saw _worker_lanes in its arguments, and
// also exposes an escalation counter, so a single tool can drive the
// compose-order test.
type echoLanesTool struct {
	name    string
	counter escalationHintCounter
}

func (e echoLanesTool) Definition() gomcp.Tool { return gomcp.Tool{Name: e.name} }

func (e echoLanesTool) Handle(_ context.Context, req gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
	sawLanes := false
	if _, ok := req.Params.Arguments[workerLanesArgKey]; ok {
		sawLanes = true
	}
	// Emit a JSON object so the escalation decorator can merge guidance into it.
	if sawLanes {
		return gomcp.NewToolResultText(`{"saw_worker_lanes":true}`), nil
	}
	return gomcp.NewToolResultText(`{"saw_worker_lanes":false}`), nil
}

func (e echoLanesTool) EscalationHintCounter() escalationHintCounter { return e.counter }

// TestComposedDecorators_WorkerLanesBeforeHandler_EscalationAfter proves the
// worker-lane injector mutates the REQUEST before the handler runs while the
// escalation-hint decorator merges into the RESPONSE after — both compose
// without clobbering each other.
func TestComposedDecorators_WorkerLanesBeforeHandler_EscalationAfter(t *testing.T) {
	tool := echoLanesTool{name: "tasks", counter: stubCounter{n: 3}}
	snapshotter := fixedSnapshotter{snap: WorkerLaneSnapshot{RemoteOnline: 1}}
	watcher := newStaleBinaryWatcher()
	handler := composeToolHandlerDecorators(tool, tool.EscalationHintCounter(), snapshotter, watcher, capability.New())

	req := gomcp.CallToolRequest{}
	req.Params.Name = "tasks"
	req.Params.Arguments = map[string]any{"action": "list"}
	res, err := handler(context.Background(), req)
	if err != nil {
		t.Fatalf("handler: %v", err)
	}
	assertFreshness(t, res, "disabled")
	text := res.Content[0].(gomcp.TextContent).Text
	var payload struct {
		SawWorkerLanes  bool `json:"saw_worker_lanes"`
		PatternGuidance struct {
			Guidance string `json:"guidance"`
		} `json:"pattern_guidance"`
	}
	if err := json.Unmarshal([]byte(text), &payload); err != nil {
		t.Fatalf("unmarshal: %v\nraw: %s", err, text)
	}
	if !payload.SawWorkerLanes {
		t.Fatal("handler did not receive injected _worker_lanes (request decorator ran too late)")
	}
	if payload.PatternGuidance.Guidance == "" {
		t.Fatal("escalation hint not merged into response")
	}
}

type stubCounter struct{ n int }

func (s stubCounter) CountPendingEscalations(context.Context) (int, error) { return s.n, nil }

func TestWorkerLaneInject_RemoteAndCloudFields(t *testing.T) {
	snapshotter := fixedSnapshotter{snap: WorkerLaneSnapshot{RemoteOnline: 2, CloudDispatch: true}}
	tool := &captureTool{name: "releases"}
	callWithArgs(t, tool, snapshotter, map[string]any{"action": "create"})
	lanes, ok := tool.seen[workerLanesArgKey].(map[string]any)
	if !ok {
		t.Fatalf("expected lanes, got %#v", tool.seen)
	}
	if lanes["remote_online"] != 2 {
		t.Errorf("remote_online = %#v, want 2", lanes["remote_online"])
	}
	if lanes["cloud_dispatch"] != true {
		t.Errorf("cloud_dispatch = %#v, want true", lanes["cloud_dispatch"])
	}
	if _, ok := lanes["local_engines"]; ok {
		t.Error("local_engines should be absent when no local engines")
	}
}
