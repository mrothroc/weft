package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/mark3labs/mcp-go/server"
	"wefthq.dev/weft/internal/plugin"
)

type exactIntegerTestTransport struct {
	requests []json.RawMessage
}

func (p *exactIntegerTestTransport) Send(_ context.Context, request *plugin.Request) (*plugin.Response, error) {
	p.requests = append(p.requests, request.Params)
	return &plugin.Response{Result: json.RawMessage(`{"ok":true}`)}, nil
}

func (p *exactIntegerTestTransport) Listen(context.Context) <-chan plugin.Message { return nil }
func (p *exactIntegerTestTransport) Close() error                                 { return nil }

func TestExactIntegerArgumentsThroughMCPStdio(t *testing.T) {
	hooks := &server.Hooks{}
	s := server.NewMCPServer("fixture", "test", server.WithHooks(hooks), server.WithToolCapabilities(false))
	stdio := server.NewStdioServer(s)
	installExactIntegerCapture(hooks, stdio)
	transport := &exactIntegerTestTransport{}
	exact := map[string]any{"type": "integer", "x-weft-exact-integer": true}
	tool := NewPluginProxyTool("probe", "probe", map[string]any{
		"properties": map[string]any{
			"exact": exact, "ordinary": map[string]any{"type": "integer"},
			"nested": map[string]any{"type": "object", "properties": map[string]any{"inner": exact}},
		},
	}, transport, "tools", 0)
	s.AddTool(tool.Definition(), tool.Handle)
	input := strings.NewReader(`{"jsonrpc":"2.0","method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{},"clientInfo":{"name":"fixture","version":"1"}},"id":1}
{"jsonrpc":"2.0","method":"notifications/initialized"}
{"jsonrpc":"2.0","method":"tools/call","params":{"name":"probe","arguments":{"exact":1.00000000000000001,"ordinary":2.00000000000000001,"nested":{"inner":3.00000000000000001}}},"id":2}
{"jsonrpc":"2.0","method":"tools/call","params":{"name":"probe","arguments":{"exact":4.0}},"id":2}
`)
	var stdout bytes.Buffer
	if err := listenMCPStdio(t.Context(), stdio, input, &stdout, mcpMaxFrameBytes); err != nil {
		t.Fatal(err)
	}
	if len(transport.requests) != 2 {
		t.Fatalf("forwarded %d requests: %s", len(transport.requests), stdout.String())
	}
	first, second := string(transport.requests[0]), string(transport.requests[1])
	for _, want := range []string{`"exact":1.00000000000000001`, `"ordinary":2`, `"inner":3.00000000000000001`} {
		if !strings.Contains(first, want) {
			t.Errorf("first call needs %s: %s", want, first)
		}
	}
	if !strings.Contains(second, `"exact":4.0`) || strings.Contains(second, "nested") {
		t.Errorf("second call failed to isolate capture: %s", second)
	}
}
