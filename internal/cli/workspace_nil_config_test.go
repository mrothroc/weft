package cli

import (
	"strings"
	"testing"

	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/plugin"
)

// TestResolveWorkspacePlugins_RefusesNilConfig pins the fail-closed contract
// for a missing resolved config: the workspace boot must refuse rather than
// discover, load and activate plugins with no enablement policy in hand.
func TestResolveWorkspacePlugins_RefusesNilConfig(t *testing.T) {
	discovered := false
	origDiscover := workspaceDiscover
	workspaceDiscover = func(string, *config.Config, ...bool) ([]plugin.DiscoveredPlugin, error) {
		discovered = true
		return nil, nil
	}
	t.Cleanup(func() { workspaceDiscover = origDiscover })

	pm := plugin.NewPluginManager()
	t.Cleanup(func() { _ = pm.Close() })
	err := resolveWorkspacePlugins(pm, t.TempDir(), "", nil, true)
	if err == nil || !strings.Contains(err.Error(), "config") {
		t.Fatalf("resolveWorkspacePlugins(nil config) error = %v, want a refusal naming the config", err)
	}
	if discovered {
		t.Fatal("workspace boot discovered plugins without a resolved config")
	}
}
