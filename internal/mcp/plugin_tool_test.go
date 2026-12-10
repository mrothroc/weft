package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"wefthq.dev/weft/internal/plugin"
)

func TestSkeleton_PingViaMCP(t *testing.T) {
	transport := &pingMCPTransport{}
	tool := NewPluginProxyTool("ping", "Ping", FlattenPluginSchema(loadMCPPingSchema(t)), transport, "tools", time.Second)

	req := gomcp.CallToolRequest{}
	req.Params.Name = "ping"
	req.Params.Arguments = map[string]any{"action": "status"}

	result, err := tool.Handle(context.Background(), req)
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if result.IsError {
		t.Fatalf("result is error: %#v", result)
	}
	if transport.tool != "ping" || transport.arguments["action"] != "status" {
		t.Fatalf("envelope = tool %q args %#v", transport.tool, transport.arguments)
	}
	if len(result.Content) == 0 {
		t.Fatal("missing result content")
	}
	text, ok := result.Content[0].(gomcp.TextContent)
	if !ok {
		t.Fatalf("content = %T", result.Content[0])
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(text.Text), &out); err != nil {
		t.Fatalf("unmarshal result: %v", err)
	}
	if out["status"] != "ok" || out["plugin"] != "weft-local" {
		t.Fatalf("result = %#v", out)
	}
}

func TestPluginProxyToolDefinitionCachesRawSchema(t *testing.T) {
	schema := map[string]any{
		"properties": map[string]any{
			"action": map[string]any{
				"type": "string",
				"enum": []any{"list"},
			},
		},
		"oneOf": []any{
			map[string]any{
				"properties": map[string]any{
					"action": map[string]any{"const": "list"},
					"limit":  map[string]any{"type": "integer"},
				},
			},
		},
	}
	tool := NewPluginProxyTool("cached", "Cached", schema, nil, "tools", 0)

	first := tool.Definition()
	second := tool.Definition()

	if len(first.RawInputSchema) == 0 || len(second.RawInputSchema) == 0 {
		t.Fatalf("RawInputSchema missing: first=%d second=%d", len(first.RawInputSchema), len(second.RawInputSchema))
	}
	if &first.RawInputSchema[0] != &second.RawInputSchema[0] {
		t.Fatal("Definition did not return the cached RawInputSchema backing slice")
	}

	var emitted map[string]any
	if err := json.Unmarshal(first.RawInputSchema, &emitted); err != nil {
		t.Fatalf("unmarshal RawInputSchema: %v", err)
	}
	if emitted["type"] != "object" {
		t.Fatalf("type = %#v, want object", emitted["type"])
	}
	if _, ok := emitted["oneOf"]; ok {
		t.Fatalf("oneOf was not stripped from emitted schema: %#v", emitted["oneOf"])
	}
	props, ok := emitted["properties"].(map[string]any)
	if !ok {
		t.Fatalf("properties = %T, want map[string]any", emitted["properties"])
	}
	if _, ok := props["limit"]; !ok {
		t.Fatalf("flattened branch property missing from emitted schema: %#v", props)
	}
}

// TestMergePropDefConflictLogsAtDebug pins the severity of the oneOf
// attribute-conflict diagnostic. These conflicts are benign first-wins
// resolutions (plugin schemas intentionally reuse property names across
// oneOf branches with per-branch descriptions), so they must log at Debug
// — not Warn — to keep them out of normal CLI output. They must still be
// reachable when Debug diagnostics are requested (no-stub: not swallowed),
// and the "keep first-seen value" resolution must be unchanged.
// Regression for an earlier fix to this diagnostic severity.
func TestMergePropDefConflictLogsAtDebug(t *testing.T) {
	// A schema whose two oneOf branches declare the same property
	// ("filter") with a conflicting non-enum attribute ("description").
	conflictSchema := func() map[string]any {
		return map[string]any{
			"properties": map[string]any{
				"action": map[string]any{"type": "string"},
			},
			"oneOf": []any{
				map[string]any{
					"properties": map[string]any{
						"filter": map[string]any{
							"type":        "string",
							"description": "First-seen description",
						},
					},
				},
				map[string]any{
					"properties": map[string]any{
						"filter": map[string]any{
							"type":        "string",
							"description": "Conflicting later description",
						},
					},
				},
			},
		}
	}

	prev := slog.Default()
	t.Cleanup(func() { slog.SetDefault(prev) })

	const conflictMsg = "conflicting attribute across oneOf branches"

	// At Warn level the conflict diagnostic must NOT appear (this is what
	// kept normal + -v CLI output flooded before the fix).
	var warnBuf bytes.Buffer
	slog.SetDefault(slog.New(slog.NewTextHandler(&warnBuf, &slog.HandlerOptions{Level: slog.LevelWarn})))
	flatWarn := FlattenPluginSchema(conflictSchema())
	if strings.Contains(warnBuf.String(), conflictMsg) {
		t.Fatalf("conflict diagnostic leaked at Warn level (should be Debug-only):\n%s", warnBuf.String())
	}

	// At Debug level the conflict diagnostic MUST appear — proving it is
	// re-leveled, not silently swallowed.
	var debugBuf bytes.Buffer
	slog.SetDefault(slog.New(slog.NewTextHandler(&debugBuf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	flatDebug := FlattenPluginSchema(conflictSchema())
	if !strings.Contains(debugBuf.String(), conflictMsg) {
		t.Fatalf("conflict diagnostic missing at Debug level (must surface, not be swallowed):\n%s", debugBuf.String())
	}

	// The "keep first-seen value" merge resolution must be unchanged in
	// both cases.
	for _, flat := range []map[string]any{flatWarn, flatDebug} {
		props, ok := flat["properties"].(map[string]any)
		if !ok {
			t.Fatalf("flattened properties = %T, want map[string]any", flat["properties"])
		}
		filter, ok := props["filter"].(map[string]any)
		if !ok {
			t.Fatalf("flattened filter prop = %T, want map[string]any", props["filter"])
		}
		if got := filter["description"]; got != "First-seen description" {
			t.Fatalf("first-wins resolution changed: description = %v, want %q", got, "First-seen description")
		}
	}
}

var benchmarkToolDefinition gomcp.Tool
var benchmarkEqualsJSON bool

func BenchmarkPluginProxyToolDefinition(b *testing.B) {
	tool := NewPluginProxyTool("releases", "Releases", loadMCPToolSchema(b, "releases"), nil, "tools", time.Second)
	benchmarkToolDefinition = tool.Definition()

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		benchmarkToolDefinition = tool.Definition()
	}
}

func BenchmarkEqualsJSON_NestedMap(b *testing.B) {
	nested := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"filter": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"status": map[string]any{
						"type": "string",
						"enum": []any{"red", "green", "blue"},
					},
				},
			},
			"labels": map[string]any{
				"type":  "array",
				"items": map[string]any{"type": "string"},
			},
		},
		"required": []any{"action"},
	}
	left := any(nested)
	right := any(nested)

	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		benchmarkEqualsJSON = equalsJSON(left, right)
	}
}

type pingMCPTransport struct {
	tool      string
	arguments map[string]any
}

func (p *pingMCPTransport) Send(_ context.Context, req *plugin.Request) (*plugin.Response, error) {
	var envelope struct {
		Tool      string         `json:"tool"`
		Arguments map[string]any `json:"arguments"`
	}
	if err := json.Unmarshal(req.Params, &envelope); err != nil {
		return nil, err
	}
	p.tool = envelope.Tool
	p.arguments = envelope.Arguments
	return &plugin.Response{
		Type:      plugin.TypeResponse,
		RequestID: req.RequestID,
		Result:    json.RawMessage(`{"status":"ok","plugin":"weft-local","version":"0.1.0"}`),
	}, nil
}

func (p *pingMCPTransport) Listen(context.Context) <-chan plugin.Message {
	ch := make(chan plugin.Message)
	close(ch)
	return ch
}

func (p *pingMCPTransport) Close() error { return nil }

func loadMCPPingSchema(t *testing.T) map[string]any {
	t.Helper()
	return loadMCPToolSchema(t, "ping")
}

func loadMCPToolSchema(tb testing.TB, name string) map[string]any {
	tb.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "plugins", "weft-local", "schemas", name+".json"))
	if err != nil {
		tb.Fatalf("read %s schema: %v", name, err)
	}
	var schema map[string]any
	if err := json.Unmarshal(data, &schema); err != nil {
		tb.Fatalf("unmarshal %s schema: %v", name, err)
	}
	return schema
}
