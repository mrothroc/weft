package app

import (
	"testing"

	gomcp "github.com/mark3labs/mcp-go/mcp"

	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestDaemonQueueReadHintIsOpaque(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, hint := range []string{"  {{not a template: '}}\n x  ", "nonsense { broken JSON [", ""} {
		t.Run(hint, func(t *testing.T) {
			ft := &fakeStorageTransport{}
			pm := plugin.NewPluginManager()
			pm.InsertTestPlugin("opaque-provider", &plugin.ManagedPlugin{Discovered: plugin.DiscoveredPlugin{Manifest: &plugin.Manifest{Name: "opaque-provider", Components: plugin.NewComponentMap(map[string]*plugin.Component{"daemon": {Enabled: true, Config: map[string]interface{}{"queue_read_hint": hint}}})}}, Transport: ft, State: plugin.StateActive, ActiveComps: map[string]bool{"daemon": true}})
			registry := mustExecutorRegistry(t)
			deps, _, _ := buildDaemonToolDeps(t.TempDir(), "", registry, mcp.DispatchDeps{}, nil, nil, plugin.NewComponentRouter(pm), nil, nil, runtimepath.Capture())
			tool := mcp.NewDaemonToolWithDeps(registry, deps)
			req := gomcp.CallToolRequest{}
			req.Params.Arguments = map[string]any{"action": "queue"}
			prior := len(ft.requests)
			got, err := tool.Handle(t.Context(), req)
			want := "queue listing unavailable: no queue admin configured"
			if hint != "" {
				want += "; " + hint
			}
			if err != nil || !got.IsError || got.Content[0].(gomcp.TextContent).Text != want {
				t.Fatalf("opaque hint: %+v / %v", got, err)
			}
			if len(ft.requests) != prior {
				t.Fatal("hint caused a backend call")
			}
		})
	}
}
