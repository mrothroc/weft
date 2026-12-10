package mcp

import (
	"errors"
	"testing"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"wefthq.dev/weft/internal/plugin"
)

func TestPluginAuthRequestProtocolRefusal(t *testing.T) {
	wire := &plugin.ProtocolError{
		Code:    "UNAUTHORIZED",
		Message: "session expired",
		Details: map[string]any{"next_action": "retry after recovery"},
	}
	manager := plugin.NewPluginManager()
	manager.InsertTestPlugin("auth-provider", &plugin.ManagedPlugin{
		Discovered: plugin.DiscoveredPlugin{
			Manifest: &plugin.Manifest{Name: "auth-provider"},
			Source:   plugin.SourceUser,
		},
		Transport:   &errorMCPTransport{response: &plugin.Response{Error: wire}},
		State:       plugin.StateActive,
		ActiveComps: map[string]bool{"auth": true},
	})
	tool := &AuthTool{componentRouter: plugin.NewComponentRouter(manager)}
	_, err := tool.pluginAuthRequest(t.Context(), "refresh", nil)
	t.Run("message", func(t *testing.T) {
		if err == nil || err.Error() != "session expired" {
			t.Fatalf("error = %q, want %q", err, "session expired")
		}
		result, err := tool.handleRefresh(t.Context())
		if err != nil || result == nil || !result.IsError || len(result.Content) != 1 {
			t.Fatalf("refresh result = %#v, error = %v", result, err)
		}
		const want = "refresh failed: plugin auth refresh: session expired. Call auth action=login to authenticate."
		if content, ok := result.Content[0].(gomcp.TextContent); !ok || content.Text != want {
			t.Fatalf("refresh content = %#v, want %q", result.Content[0], want)
		}
	})
	t.Run("code_and_details", func(t *testing.T) {
		var refusal *plugin.ProtocolError
		if !errors.As(err, &refusal) {
			t.Fatalf("errors.As(*ProtocolError) = false for %v", err)
		}
		if refusal.Code != "UNAUTHORIZED" || refusal.Details["next_action"] != "retry after recovery" {
			t.Errorf("code = %q, next_action = %v", refusal.Code, refusal.Details["next_action"])
		}
	})
}
