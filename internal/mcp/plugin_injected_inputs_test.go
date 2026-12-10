package mcp

import (
	"context"
	"encoding/json"
	"testing"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"wefthq.dev/weft/core/plugin"
)

func TestWorkerLaneInjectionRequiresDeclaration(t *testing.T) {
	for _, tc := range []struct {
		name, tool, action string
		guarded            bool
	}{
		{name: "tasks/create", tool: "tasks", action: "create"},
		{name: "tasks/list", tool: "tasks", action: "list"},
		{name: "releases/create", tool: "releases", action: "create"},
		{name: "releases/list", tool: "releases", action: "list"},
		{name: "guarded/tasks/create", tool: "tasks", action: "create", guarded: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			properties := map[string]any{
				"action": map[string]any{"type": "string", "enum": []any{"create", "list"}},
			}
			schema := map[string]any{
				"type":                 "object",
				"properties":           properties,
				"additionalProperties": false,
			}
			transport := &strictInjectionTransport{properties: properties}
			var tool Tool = NewPluginProxyTool(tc.tool, "", schema, transport, "", 0)
			if tc.guarded {
				tool = WithProjectWriteAdmission([]Tool{tool}, func() error { return nil })[0]
			}
			snapshotter := &countingInjectionSnapshotter{
				snap: WorkerLaneSnapshot{RemoteOnline: 1},
			}
			handler := wrapToolHandlerWithWorkerLanes(tool, tool.Handle, snapshotter)
			req := gomcp.CallToolRequest{}
			req.Params.Name = tc.tool
			req.Params.Arguments = map[string]any{"action": tc.action}
			result, err := handler(t.Context(), req)
			if err != nil {
				t.Fatal(err)
			}
			if _, injected := transport.arguments[workerLanesArgKey]; injected {
				t.Errorf("forwarded unexpected %s: %v", workerLanesArgKey, transport.arguments)
			}
			if result.IsError {
				t.Errorf("strict plugin rejected request: %v", result.Content)
			}
			if transport.arguments["action"] != tc.action {
				t.Errorf("forwarded arguments = %v, want action %q", transport.arguments, tc.action)
			}
			if snapshotter.calls != 0 {
				t.Errorf("snapshot calls = %d, want 0", snapshotter.calls)
			}
		})
	}
}

type strictInjectionTransport struct {
	plugin.Transport
	properties map[string]any
	arguments  map[string]any
}

func (s *strictInjectionTransport) Send(_ context.Context, req *plugin.Request) (*plugin.Response, error) {
	var params struct {
		Arguments map[string]any `json:"arguments"`
	}
	if err := json.Unmarshal(req.Params, &params); err != nil {
		return nil, err
	}
	s.arguments = params.Arguments
	for name := range s.arguments {
		if _, allowed := s.properties[name]; !allowed {
			return &plugin.Response{Error: &plugin.ProtocolError{
				Code:    "INVALID_PARAMS",
				Message: "unsupported parameter " + name,
			}}, nil
		}
	}
	return &plugin.Response{Result: json.RawMessage(`{}`)}, nil
}

type countingInjectionSnapshotter struct {
	snap  WorkerLaneSnapshot
	calls int
}

func (s *countingInjectionSnapshotter) Snapshot(context.Context) WorkerLaneSnapshot {
	s.calls++
	return s.snap
}

func TestPluginInjectionPolicy(t *testing.T) {
	declared := map[string]any{"list": map[string]any{workerLanesArgKey: true}}
	for _, tc := range []struct {
		name, action string
		declaration  map[string]any
		guarded      bool
		wantCalls    int
	}{
		{name: "listed", action: "list", declaration: declared, wantCalls: 1},
		{name: "unlisted", action: "create", declaration: declared},
		{name: "empty declaration", action: "list", declaration: map[string]any{}},
		{name: "guarded listed", action: "list", declaration: declared, guarded: true, wantCalls: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			schema := map[string]any{"x-weft-injected-inputs": tc.declaration}
			transport := &strictInjectionTransport{properties: map[string]any{
				"action":          nil,
				workerLanesArgKey: nil,
			}}
			var tool Tool = NewPluginProxyTool("tasks", "", schema, transport, "", 0)
			if tc.guarded {
				tool = WithProjectWriteAdmission([]Tool{tool}, func() error { return nil })[0]
			}
			snapshotter := &countingInjectionSnapshotter{
				snap: WorkerLaneSnapshot{LocalEngines: []string{"test"}},
			}
			handler := wrapToolHandlerWithWorkerLanes(tool, tool.Handle, snapshotter)
			req := gomcp.CallToolRequest{}
			req.Params.Name = "tasks"
			req.Params.Arguments = map[string]any{"action": tc.action}
			result, err := handler(t.Context(), req)
			if err != nil {
				t.Fatal(err)
			}
			if result.IsError || transport.arguments["action"] != tc.action {
				t.Fatalf("result = %v, arguments = %v", result.Content, transport.arguments)
			}
			if _, injected := transport.arguments[workerLanesArgKey]; injected != (tc.wantCalls == 1) {
				t.Errorf("forwarded arguments = %v, want _worker_lanes present = %t", transport.arguments, tc.wantCalls == 1)
			}
			if snapshotter.calls != tc.wantCalls {
				t.Errorf("snapshot calls = %d, want %d", snapshotter.calls, tc.wantCalls)
			}
		})
	}
}
