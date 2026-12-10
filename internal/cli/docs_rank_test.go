package cli

import (
	"context"
	"fmt"
	"strings"
	"testing"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"wefthq.dev/weft/internal/app"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
)

func TestBundleDocsMCPWinnerOrderIndependent(t *testing.T) {
	// Each manager has a fresh topic so global upserts cannot mask enumeration.
	// The unit permutation test deterministically proves order independence;
	// this test exercises the production map and metadata plumbing itself.
	for iteration := 0; iteration < 32; iteration++ {
		pm := plugin.NewPluginManager()
		topic := fmt.Sprintf("map-rank-proof-%d", iteration)
		for _, tier := range []string{plugin.SourceBundled, plugin.SourceEmbedded, plugin.SourceUser, plugin.SourceProject} {
			body := tier
			owner := map[string]string{plugin.SourceBundled: "a-bundled", plugin.SourceEmbedded: "b-embedded", plugin.SourceUser: "c-user", plugin.SourceProject: "z-project"}[tier]
			manifest := &plugin.Manifest{Name: owner, Bundle: &plugin.Bundle{Docs: []plugin.BundleDoc{{Topic: topic, Description: tier, Path: "doc.md"}}}}
			pm.InsertTestPlugin(owner, &plugin.ManagedPlugin{Discovered: plugin.DiscoveredPlugin{Manifest: manifest, Source: tier, ReadFile: func(string) ([]byte, error) { return []byte(body), nil }}})
		}
		tool := mcp.NewDocsTool("")
		app.RegisterManagedPluginDocs(pm, tool, nil)
		read := func(action string) string {
			req := gomcp.CallToolRequest{}
			req.Params.Arguments = map[string]any{"action": action, "topic": topic}
			result, err := tool.Handle(context.Background(), req)
			if err != nil || result.IsError {
				t.Fatalf("MCP %s: %v %+v", action, err, result)
			}
			return result.Content[0].(gomcp.TextContent).Text
		}
		if got := read("get"); got != "project" {
			t.Fatalf("map iteration %d: winner %q", iteration, got)
		}
		listing := read("list")
		if strings.Count(listing, "- **"+topic+"**:") != 1 || !strings.Contains(listing, "- **"+topic+"**: project\n") {
			t.Fatalf("list/body ownership disagrees: %s", listing)
		}
	}
}
