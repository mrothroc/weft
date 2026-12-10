package cli

import (
	"testing"
	"wefthq.dev/weft/internal/capability"
	"wefthq.dev/weft/internal/plugin"
)

func TestWorkerDaemonCapabilitySourceMetadata(t *testing.T) {
	reg := capability.New()
	reg.Register(capability.Capability{Name: "example:inspect", Source: "bundled", Component: "tools", SourceRank: plugin.PluginSourceRank(plugin.SourceBundled), DiscoverySource: plugin.SourceBundled})
	mp := &plugin.ManagedPlugin{Discovered: plugin.DiscoveredPlugin{Source: plugin.SourceInstalled, Manifest: &plugin.Manifest{Name: "installed", Components: plugin.NewComponentMap(map[string]*plugin.Component{"daemon": {Enabled: true, Capabilities: []plugin.CapabilityDecl{{Name: "example:inspect", Trust: "cloud", Category: "opaque", Label: "installed label"}}}})}}}
	registerWorkerDaemonManifestCapabilities(mp, reg)
	got := reg.All()
	if len(got) != 1 || got[0].Source != "installed" || got[0].DiscoverySource != plugin.SourceInstalled || got[0].Component != "daemon" || got[0].SourceRank != plugin.PluginSourceRank(plugin.SourceInstalled) || got[0].Trust != capability.TrustCloud || got[0].Label != "installed label" || reg.Sovereignty() != "CLOUD" {
		t.Fatalf("worker registration lost winning metadata: %+v", got)
	}
	registerWorkerDaemonManifestCapabilities(nil, reg)
	if reg.All()[0].Source != "bundled" || reg.Sovereignty() != "LOCAL" {
		t.Fatalf("removed daemon did not promote fallback: %+v", reg.All())
	}
}
