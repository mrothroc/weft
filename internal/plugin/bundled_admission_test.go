package plugin

import (
	"errors"
	"testing"
)

func TestRequireBundledRuntime(t *testing.T) {
	const bundledName = "weft-local"
	components := NewComponentMap(map[string]*Component{"daemon": {Enabled: true}, "gates": {Enabled: true}})
	manifest := &Manifest{Name: bundledName, Components: components}
	for _, tc := range []struct {
		name, owner, source string
		required            []string
		refuse              bool
	}{
		{name: "missing bundle wins", required: []string{"daemon", "gates"}, refuse: true},
		{name: "project replacement", owner: bundledName, source: SourceProject, required: []string{"daemon", "gates"}},
		{name: "user replacement", owner: bundledName, source: SourceUser, required: []string{"daemon", "gates"}},
		{name: "alternate owner", owner: "alternate", source: SourceProject, required: []string{"daemon", "gates"}},
		{name: "undeclared component", required: []string{"storage"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pm := NewPluginManager()
			pm.InsertTestPlugin(bundledName, &ManagedPlugin{
				Discovered: DiscoveredPlugin{Manifest: manifest, Source: SourceEmbedded, missingBundledRuntime: manifest},
				State:      StateFailed,
			})
			if tc.owner != "" {
				pm.InsertTestPlugin(tc.owner, &ManagedPlugin{
					Discovered:  DiscoveredPlugin{Manifest: &Manifest{Name: tc.owner, Components: components}, Source: tc.source},
					Transport:   &routerMockTransport{},
					State:       StateActive,
					ActiveComps: map[string]bool{"daemon": true, "gates": true},
				})
			}
			err := pm.RequireBundledRuntime(tc.required...)
			if tc.refuse {
				var missing *BundledPluginBinaryMissingError
				if !errors.As(err, &missing) || missing.Plugin != bundledName || missing.ErrorCode() != "BUNDLED_PLUGIN_BINARY_MISSING" {
					t.Fatalf("want typed refusal for %s, got %v", bundledName, err)
				}
			} else if err != nil {
				t.Fatalf("want admission, got %v", err)
			}
		})
	}
	t.Run("nil manager", func(t *testing.T) {
		var pm *PluginManager
		if err := pm.RequireBundledRuntime("gates"); err != nil {
			t.Fatal(err)
		}
	})
}
