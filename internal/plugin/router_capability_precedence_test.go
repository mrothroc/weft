package plugin

import (
	"fmt"
	"testing"

	"wefthq.dev/weft/internal/capability"
)

const capabilityPrecedenceName = "review:code"

// capabilityProviderPlugin is a minimal active plugin owning one enabled
// component that advertises the shared capability under test.
func capabilityProviderPlugin(name, source, component string) *ManagedPlugin {
	return &ManagedPlugin{
		Discovered: DiscoveredPlugin{
			Manifest: &Manifest{
				Name: name,
				Components: NewComponentMap(map[string]*Component{
					component: {
						Enabled:      true,
						Capabilities: []CapabilityDecl{{Name: capabilityPrecedenceName, Category: "review", Trust: "cloud"}},
					},
				}),
			},
			Source: source,
		},
		Transport:   &routerMockTransport{name: name},
		State:       StateActive,
		ActiveComps: map[string]bool{component: true},
	}
}

// capabilityProviderContribution mirrors how activation publishes a manifest
// capability to the registry, so the test can prove the router agrees with the
// registry's own precedence resolution.
func capabilityProviderContribution(name, source, component string) capability.Capability {
	return capability.Capability{
		Name:            capabilityPrecedenceName,
		Category:        "review",
		Trust:           capability.TrustCloud,
		Source:          name,
		Component:       component,
		DiscoverySource: source,
		SourceRank:      PluginSourceRank(source),
	}
}

var capabilityProviderTiers = []struct {
	name      string
	source    string
	component string
}{
	{"bundled-provider", SourceBundled, "bundled_tools"},
	{"embedded-provider", SourceEmbedded, "embedded_tools"},
	{"installed-provider", SourceInstalled, "installed_tools"},
	{"project-provider", SourceProject, "project_tools"},
}

// TestComponentRouterCharacterization_SourcePrecedence pins the historical
// order-dependent lookup to the required behavior: with several active plugins
// advertising one capability, ComponentForCapability now returns the source
// precedence winner regardless of load order, in agreement with the capability
// registry. Before the fix the first map-iteration match won, so the project
// provider could lose to a lower tier.
func TestComponentRouterCharacterization_SourcePrecedence(t *testing.T) {
	for _, reverse := range []bool{false, true} {
		t.Run(fmt.Sprintf("reverse=%t", reverse), func(t *testing.T) {
			pm := NewPluginManager()
			for i := range capabilityProviderTiers {
				tier := capabilityProviderTiers[i]
				if reverse {
					tier = capabilityProviderTiers[len(capabilityProviderTiers)-1-i]
				}
				pm.InsertTestPlugin(tier.name, capabilityProviderPlugin(tier.name, tier.source, tier.component))
			}

			reg := capability.New()
			var contributions []capability.Capability
			for _, tier := range capabilityProviderTiers {
				contributions = append(contributions, capabilityProviderContribution(tier.name, tier.source, tier.component))
			}
			if err := reg.ReplaceNamespace("manifest", contributions); err != nil {
				t.Fatalf("publish registry contributions: %v", err)
			}
			winner := reg.All()
			if len(winner) != 1 {
				t.Fatalf("registry winner count = %d, want 1", len(winner))
			}

			router := NewComponentRouter(pm)
			// Repeated lookups exercise different map iteration orders; the
			// answer must not move.
			for i := 0; i < 64; i++ {
				got, ok := router.ComponentForCapability(capabilityPrecedenceName)
				if !ok {
					t.Fatalf("iteration %d: no provider found", i)
				}
				if got != winner[0].Component {
					t.Fatalf("iteration %d: router component = %q, registry winner = %q", i, got, winner[0].Component)
				}
			}
			if got, _ := router.ComponentForCapability(capabilityPrecedenceName); got != "project_tools" {
				t.Fatalf("project tier must win: got %q", got)
			}
		})
	}
}

// TestComponentRouter_ComponentForCapabilitySourceTieBreak verifies the equal
// rank tie-break matches the registry: ascending plugin id, then component.
func TestComponentRouter_ComponentForCapabilitySourceTieBreak(t *testing.T) {
	pm := NewPluginManager()
	// Insert the lexicographically greater provider first so an order-sensitive
	// implementation would pick it.
	pm.InsertTestPlugin("z-provider", capabilityProviderPlugin("z-provider", SourceInstalled, "z_tools"))
	pm.InsertTestPlugin("a-provider", capabilityProviderPlugin("a-provider", SourceInstalled, "a_tools"))

	reg := capability.New()
	if err := reg.ReplaceNamespace("manifest", []capability.Capability{
		capabilityProviderContribution("z-provider", SourceInstalled, "z_tools"),
		capabilityProviderContribution("a-provider", SourceInstalled, "a_tools"),
	}); err != nil {
		t.Fatalf("publish registry contributions: %v", err)
	}

	got, ok := NewComponentRouter(pm).ComponentForCapability(capabilityPrecedenceName)
	if !ok || got != "a_tools" {
		t.Fatalf("tie-break router component = %q, ok = %t; want a_tools", got, ok)
	}
	if winner := reg.All(); len(winner) != 1 || winner[0].Component != got {
		t.Fatalf("router %q disagrees with registry winner %+v", got, winner)
	}
}

// TestComponentRouter_ComponentForCapabilitySingleProviderPerTier verifies the
// unchanged single-provider behavior across every source tier.
func TestComponentRouter_ComponentForCapabilitySingleProviderPerTier(t *testing.T) {
	for _, tier := range capabilityProviderTiers {
		t.Run(tier.source, func(t *testing.T) {
			pm := NewPluginManager()
			pm.InsertTestPlugin(tier.name, capabilityProviderPlugin(tier.name, tier.source, tier.component))

			got, ok := NewComponentRouter(pm).ComponentForCapability(capabilityPrecedenceName)
			if !ok {
				t.Fatalf("single %s provider not resolved", tier.source)
			}
			if got != tier.component {
				t.Fatalf("single %s provider = %q, want %q", tier.source, got, tier.component)
			}
		})
	}
}
