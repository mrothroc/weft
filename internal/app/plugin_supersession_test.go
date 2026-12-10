package app

import (
	"os"
	"slices"
	"sort"
	"testing"

	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/plugin"
)

func loadWeftLocalManifest(t *testing.T) *plugin.Manifest {
	t.Helper()

	raw, err := os.ReadFile(localManifestRepoPath)
	if err != nil {
		t.Fatalf("read weft-local manifest %s: %v", localManifestRepoPath, err)
	}
	manifest, err := plugin.ParseManifest(raw)
	if err != nil {
		t.Fatalf("parse weft-local manifest: %v", err)
	}
	return manifest
}

// TestWeftLocalDeclaredComponents_Pinned pins the enabled component
// declarations that form the local half of retained-set reconciliation.
func TestWeftLocalDeclaredComponents_Pinned(t *testing.T) {
	local := loadWeftLocalManifest(t)

	var got []string
	for _, name := range declaredComponents(local) {
		component := manifestComponent(local, name)
		if component != nil && component.Enabled {
			got = append(got, name)
		}
	}
	sort.Strings(got)

	want := []string{"daemon", "gates", daemonproto.ComponentGitHost, "patterns", "storage"}
	if !slices.Equal(got, want) {
		t.Fatalf("weft-local's declared component set changed; "+
			"the retained-set reasoning in the doc comments of "+
			"lazy_store.go / app_bundles.go / app_plugins.go is derived "+
			"from this set and must be re-checked: got %v, want %v", got, want)
	}
	if !local.Components.Get(daemonproto.ComponentGitHost).ProtocolOnly {
		t.Fatal("the Git protocol must not admit weft-local's bundle tools on its own")
	}
}

// TestBootStdioPlugins_RetainedComponentSet guards the manifest boundary that
// determines whether weft-local boots. On 2026-07-03, an installed plugin's
// manifest in a separate private repository dropped gates, silently
// invalidating three doc comments here. This repository cannot observe that
// manifest, so this test and TestWeftLocalDeclaredComponents_Pinned pin the
// local declared set and retained-set arithmetic for each shape the other side
// might take.
func TestBootStdioPlugins_RetainedComponentSet(t *testing.T) {
	local := loadWeftLocalManifest(t)
	// productionShape is a SNAPSHOT taken 2026-07-26 of the currently-shipping
	// installed SDLC plugin's enabled declarations (verified 2026-07-26; this
	// is a property of the ACTIVE higher-precedence plugin's manifest, which
	// lives outside this repo — re-verify, do not assume). This repo cannot
	// verify the snapshot. If it goes stale, the test still guards the
	// retained-set arithmetic; only the production-shaped case label becomes
	// misleading.
	productionShape := []string{
		"auth",
		"config",
		"daemon",
		"meta",
		"patterns",
		"quest_events",
		"resources",
		"review",
		"storage",
		"tools",
		"workspace",
	}
	productionShapeWithGates := append(slices.Clone(productionShape), "gates")
	productionShapeWithGatesAndGit := append(slices.Clone(productionShapeWithGates), daemonproto.ComponentGitHost)

	tests := []struct {
		name           string
		higherDeclared []string
		want           []string
		wantBooted     bool
	}{
		{
			name:           "production_shape_installed_plugin_does_not_declare_gates",
			higherDeclared: productionShape,
			want:           []string{"gates", daemonproto.ComponentGitHost},
			wantBooted:     true,
		},
		{
			name:           "installed_plugin_also_declares_gates_local_git_protocol_only",
			higherDeclared: productionShapeWithGates,
			want:           []string{daemonproto.ComponentGitHost},
			wantBooted:     true,
		},
		{
			name:           "installed_plugin_also_declares_gates_and_git_local_fully_superseded",
			higherDeclared: productionShapeWithGatesAndGit,
			want:           []string{},
			wantBooted:     false,
		},
		{
			name:       "no_higher_precedence_plugin",
			want:       []string{"daemon", "gates", daemonproto.ComponentGitHost, "patterns", "storage"},
			wantBooted: true,
		},
		{
			name:           "installed_plugin_declares_only_storage",
			higherDeclared: []string{"storage"},
			want:           []string{"daemon", "gates", daemonproto.ComponentGitHost, "patterns"},
			wantBooted:     true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			higherSet := make(map[string]bool, len(tt.higherDeclared))
			for _, name := range tt.higherDeclared {
				higherSet[name] = true
			}

			var computed []string
			for _, name := range declaredComponents(local) {
				if !higherSet[name] {
					computed = append(computed, name)
				}
			}
			sort.Strings(computed)
			if !slices.Equal(computed, tt.want) {
				t.Fatalf("declared-set difference = %v, want pinned %v",
					computed, tt.want)
			}

			pm := plugin.NewPluginManager()
			pm.LoadDiscoveredWithTransport(plugin.DiscoveredPlugin{
				Manifest: local,
				Source:   plugin.SourceBundled,
			}, stubTransport{})

			if len(tt.higherDeclared) > 0 {
				components := make(map[string]*plugin.Component,
					len(tt.higherDeclared))
				for _, name := range tt.higherDeclared {
					components[name] = &plugin.Component{Enabled: true}
					if name == "review" {
						components[name].HandlesGateTypes = []string{"fixture_check"}
					}
				}
				pm.LoadDiscoveredWithTransport(plugin.DiscoveredPlugin{
					Manifest: &plugin.Manifest{
						Name:       "installed-sdlc-plugin",
						Transport:  "stdio",
						Components: plugin.NewComponentMap(components),
					},
					Source: plugin.SourceUser,
				}, stubTransport{})
			}

			// Deployment mode no longer gates ownership in manager_reconcile.go.
			snapshot := coreplugin.NewConfigSnapshot(nil, nil)
			if _, err := pm.Reconcile(snapshot); err != nil {
				t.Fatalf("Reconcile: %v", err)
			}

			retained := componentsOwnedBy("weft-local",
				pm.OwnershipSnapshot())
			if !slices.Equal(retained, computed) {
				t.Fatalf("weft-local retained components = %v, want %v",
					retained, computed)
			}
			for _, component := range retained {
				owner, ok := pm.OwnerForComponent(component)
				if !ok || owner != "weft-local" {
					t.Fatalf("OwnerForComponent(%q) = %q, %v; want weft-local",
						component, owner, ok)
				}
			}

			// internal/app/app_plugins.go bootStdioPlugins branches on this
			// ownership-snapshot predicate. Assert it directly to keep the test
			// hermetic and avoid spawning the real manifest binary.
			gotBooted := len(retained) > 0
			if gotBooted != tt.wantBooted {
				t.Fatalf("boot predicate len(retained)>0 = %v, want %v",
					gotBooted, tt.wantBooted)
			}
		})
	}
}
