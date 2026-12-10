package app

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"wefthq.dev/weft/internal/plugin"
)

type countedBundleTransport struct {
	providerShapeTransport
	calls int
}

func (t *countedBundleTransport) Send(ctx context.Context, req *plugin.Request) (*plugin.Response, error) {
	t.calls++
	return t.providerShapeTransport.Send(ctx, req)
}

func TestFinalizeBundleTools_BlockOnlyFinalStrictInversion(t *testing.T) {
	for _, tc := range []struct {
		name                   string
		rank                   int
		absent, disabled, core bool
		blocked                bool
	}{
		{name: "higher rejection", rank: 4, blocked: true},
		{name: "lower rejection", rank: 0},
		{name: "equal rejection", rank: 1},
		{name: "absent rejected name with nonempty selection", rank: 4, absent: true},
		{name: "disabled rejection", rank: 4, disabled: true},
		{name: "core wins", rank: 4, core: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			transport := &countedBundleTransport{providerShapeTransport: providerShapeTransport{result: json.RawMessage(`{"items":[],"total_count":7,"query":"x"}`)}}
			tool := makeActiveTool("probe", "bundled-provider", 1)
			tool.Transport = transport
			tool.Schema = inlineSchema()
			// Positive control reaches the actual transport before final selection.
			control, err := buildPluginProxyTools([]ActiveBundleTool{tool})[0].Handle(context.Background(), gomcp.CallToolRequest{})
			if err != nil || control.IsError || transport.calls != 1 {
				t.Fatalf("positive control: result=%v err=%v calls=%d", control, err, transport.calls)
			}
			rejection := bundleToolRejection{Name: "probe", PluginName: "project-provider", SourceRank: tc.rank, SchemaPath: "schemas/probe.json", Reason: "schema unavailable"}
			if tc.absent {
				rejection.Name = "absent"
				if got := bundleToolPrecedenceInversions([]ActiveBundleTool{tool}, []bundleToolRejection{rejection}); len(got) != 0 {
					t.Fatalf("absent rejected name must not fabricate an inversion: %v", got)
				}
			}
			disabled := map[string]bool{}
			if tc.disabled {
				disabled[rejection.PluginName] = true
			}
			var core []ActiveBundleTool
			if tc.core {
				c := tool
				c.OwnerPlugin = "core"
				c.SourceRank = CoreSourceRank
				core = []ActiveBundleTool{c}
			}
			selected := finalizeBundleTools([]ActiveBundleTool{tool}, []bundleToolRejection{rejection}, disabled, core)
			if len(selected) != 1 {
				t.Fatalf("selected=%v", selected)
			}
			if got := selected[0].Blocked != nil; got != tc.blocked {
				t.Fatalf("blocked=%v want %v", got, tc.blocked)
			}
			result, err := buildPluginProxyTools(selected)[0].Handle(context.Background(), gomcp.CallToolRequest{})
			if err != nil {
				t.Fatal(err)
			}
			if tc.blocked {
				if !result.IsError || transport.calls != 1 {
					t.Fatalf("expected precedence inversion refusal without transport: result=%v calls=%d", result, transport.calls)
				}
				text := result.Content[0].(gomcp.TextContent).Text
				for _, part := range []string{"probe", "project-provider", "rank 4", "bundled-provider", "rank 1", "schemas/probe.json", "schema unavailable", "Repair", "reload"} {
					if !strings.Contains(text, part) {
						t.Errorf("missing %q: %s", part, text)
					}
				}
			} else {
				if result.IsError || transport.calls != 2 {
					t.Fatalf("non-inverted tool must remain callable: result=%v calls=%d", result, transport.calls)
				}
				var shape map[string]any
				if err := json.Unmarshal([]byte(result.Content[0].(gomcp.TextContent).Text), &shape); err != nil {
					t.Fatal(err)
				}
				for _, key := range []string{"items", "total_count", "query"} {
					if _, ok := shape[key]; !ok {
						t.Fatalf("wrong provider shape: %v", shape)
					}
				}
				if _, ok := shape["action"]; ok {
					t.Fatalf("wrong provider shape: %v", shape)
				}
			}
		})
	}
}

func TestBundleInversionDiagnostic_DistinguishesRefusalFromFallback(t *testing.T) {
	var logs strings.Builder
	prior := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prior) })
	tool := makeActiveTool("probe", "bundled-provider", 1)
	rejection := bundleToolRejection{Name: "probe", PluginName: "project-provider", SourceRank: 4, PluginPath: "/override", SchemaPath: "schemas/probe.json", Reason: "missing"}
	logBundleToolPrecedenceInversions([]ActiveBundleTool{tool}, []bundleToolRejection{rejection})
	if !strings.Contains(logs.String(), "is serving") {
		t.Fatal("announce-and-continue fallback diagnostic removed")
	}
	logs.Reset()
	finalizeBundleTools([]ActiveBundleTool{tool}, []bundleToolRejection{rejection}, nil, nil)
	if strings.Contains(logs.String(), "is serving") || !strings.Contains(logs.String(), "refusing") {
		t.Fatalf("dishonest refusal diagnostic: %s", logs.String())
	}
	for _, field := range []string{"tool", "rejected_plugin", "rejected_plugin_path", "rejected_rank", "schema_path", "reason", "serving_plugin", "serving_rank"} {
		if !strings.Contains(logs.String(), `"`+field+`":`) {
			t.Errorf("missing provenance field %s", field)
		}
	}
}
