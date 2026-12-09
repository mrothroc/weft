package app

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/internal/capability"
	"wefthq.dev/weft/internal/plugin"
)

func TestActivateByManifest(t *testing.T) {
	pm := plugin.NewPluginManager()
	pm.InsertTestPlugin("example-cloud", &plugin.ManagedPlugin{
		Discovered: plugin.DiscoveredPlugin{
			Manifest: &plugin.Manifest{
				Name: "example-cloud",
				Components: plugin.NewComponentMap(map[string]*plugin.Component{
					"storage": &plugin.Component{
						Enabled:      true,
						ActivateWhen: map[string]interface{}{"mode": "cloud"},
						Capabilities: []plugin.CapabilityDecl{
							{Name: "storage:cloud", Category: "storage", Trust: "cloud", Label: "Data stored in BigQuery"},
						},
					},
					"gates": &plugin.Component{
						Enabled:      true,
						ActivateWhen: map[string]interface{}{"mode": []interface{}{"local", "cloud"}},
					},
					"review": &plugin.Component{
						HandlesGateTypes: []string{"fixture_check"},
						Enabled:          true,
						ActivateWhen:     map[string]interface{}{"mode": []interface{}{"local", "cloud"}},
						Capabilities: []plugin.CapabilityDecl{
							{Name: "review:code", Category: "review", Trust: "cloud", Label: "Code sent to cloud review service"},
						},
					},
					"workspace": &plugin.Component{
						Enabled:      true,
						ActivateWhen: map[string]interface{}{"mode": []interface{}{"local", "cloud"}},
						Capabilities: []plugin.CapabilityDecl{
							{Name: "workspace:upload", Category: "processing", Trust: "cloud", Label: "Data pushed to cloud storage"},
						},
					},
					"telemetry": &plugin.Component{
						Enabled:      true,
						ActivateWhen: map[string]interface{}{"mode": "cloud"},
						Capabilities: []plugin.CapabilityDecl{
							{Name: "telemetry:events", Category: "processing", Trust: "local", Label: "Local telemetry event stream"},
						},
					},
					"quest": &plugin.Component{
						Enabled:      true,
						ActivateWhen: map[string]interface{}{"mode": "local"},
					},
					"auth": &plugin.Component{
						Enabled: true,
					},
					"daemon": &plugin.Component{
						Enabled:      false,
						ActivateWhen: map[string]interface{}{"mode": "cloud"},
					},
				}),
			},
			Source: plugin.SourceUser,
		},
		Transport:   &appPluginMockTransport{},
		State:       plugin.StateLoaded,
		ActiveComps: make(map[string]bool),
	})

	cfg := coreplugin.NewConfigSnapshot(map[string]string{"mode": "cloud"}, nil)
	reg := capability.New()
	if err := activateByManifest(pm, cfg, reg); err != nil {
		t.Fatalf("activateByManifest: %v", err)
	}

	active := pm.ActiveComponentsFor("example-cloud")
	// Precedence-only contract (the precedence-only release): deployment mode
	// no longer gates component eligibility. Every component this manifest
	// declares ENABLED is eligible purely on source precedence — regardless of
	// whether it carries an activate_when rule. This includes "quest" (enabled,
	// activate_when=mode:local), which previously stayed dormant in cloud mode,
	// AND "auth" (enabled, NO activate_when), which previously was treated as
	// "manifest-silent" and stayed dormant. After activate_when was retired as
	// the eligibility marker, an enabled DECLARED component is owned by
	// precedence whether or not it declares activate_when.
	for _, component := range []string{"storage", "gates", "review", "workspace", "telemetry", "quest", "auth"} {
		if !active[component] {
			t.Fatalf("component %q was not activated", component)
		}
	}
	// "daemon" is enabled=false, so it is never eligible.
	for _, component := range []string{"daemon"} {
		if active[component] {
			t.Fatalf("component %q was activated unexpectedly", component)
		}
	}

	assertCapability := func(name, category string, trust capability.Trust, label string) {
		t.Helper()
		for _, cap := range reg.All() {
			if cap.Name == name {
				if cap.Category != category || cap.Trust != trust || cap.Source != "example-cloud" || cap.Label != label {
					t.Fatalf("capability %q = %+v", name, cap)
				}
				return
			}
		}
		t.Fatalf("capability %q was not registered", name)
	}
	assertCapability("storage:cloud", capability.Storage, capability.TrustCloud, "Data stored in BigQuery")
	assertCapability("review:code", capability.Review, capability.TrustCloud, "Code sent to cloud review service")
	assertCapability("workspace:upload", capability.Processing, capability.TrustCloud, "Data pushed to cloud storage")
	assertCapability("telemetry:events", capability.Processing, capability.TrustLocal, "Local telemetry event stream")
}

func TestActivateByManifestPreservesCategoryAndSkipsUnknownTrustWithWarning(t *testing.T) {
	var logs bytes.Buffer
	previousLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn})))
	defer slog.SetDefault(previousLogger)

	pm := plugin.NewPluginManager()
	pm.InsertTestPlugin("bad-caps", &plugin.ManagedPlugin{
		Discovered: plugin.DiscoveredPlugin{
			Manifest: &plugin.Manifest{
				Name: "bad-caps",
				Components: plugin.NewComponentMap(map[string]*plugin.Component{
					"gates": &plugin.Component{
						Enabled:      true,
						ActivateWhen: map[string]interface{}{"mode": "cloud"},
						Capabilities: []plugin.CapabilityDecl{
							{Name: "bad:category", Category: "unknown", Trust: "cloud", Label: "Bad category"},
							{Name: "bad:trust", Category: "review", Trust: "remote", Label: "Bad trust"},
						},
					},
				}),
			},
			Source: plugin.SourceUser,
		},
		Transport:   &appPluginMockTransport{},
		State:       plugin.StateLoaded,
		ActiveComps: make(map[string]bool),
	})

	cfg := coreplugin.NewConfigSnapshot(map[string]string{"mode": "cloud"}, nil)
	reg := capability.New()
	if err := activateByManifest(pm, cfg, reg); err != nil {
		t.Fatalf("activateByManifest: %v", err)
	}
	caps := reg.All()
	if len(caps) != 1 {
		t.Fatalf("only unknown trust should be skipped, got %+v", caps)
	}
	if caps[0].Name != "bad:category" || caps[0].Category != "unknown" {
		t.Fatalf("category should be preserved as display metadata, got %+v", caps[0])
	}
	logOutput := logs.String()
	if !strings.Contains(logOutput, "unknown trust") {
		t.Fatalf("warning log missing unknown trust: %s", logOutput)
	}
	if strings.Contains(logOutput, "unknown category") {
		t.Fatalf("category should not be validated as logic, got warning: %s", logOutput)
	}
}

// The historical cross-component characterization now requires the higher source.
func TestManifestCapabilitiesCharacterization_SourcePrecedence(t *testing.T) {
	bundled := plugin.DiscoveredPlugin{
		Source: plugin.SourceBundled,
		Manifest: &plugin.Manifest{Name: "bundled-provider", Components: plugin.NewComponentMap(map[string]*plugin.Component{
			"tools": {Enabled: true, Capabilities: []plugin.CapabilityDecl{{
				Name: "example:inspect", Category: capability.Processing, Trust: "local", Label: "Local inspection",
			}}},
		})},
	}
	installed := plugin.DiscoveredPlugin{
		Source: plugin.SourceInstalled,
		Manifest: &plugin.Manifest{Name: "installed-provider", Components: plugin.NewComponentMap(map[string]*plugin.Component{
			"storage": {Enabled: true, Capabilities: []plugin.CapabilityDecl{{
				Name: "example:inspect", Category: capability.Storage, Trust: "cloud", Label: "Remote inspection",
			}}},
		})},
	}
	if plugin.PluginSourceRank(installed.Source) <= plugin.PluginSourceRank(bundled.Source) {
		t.Fatal("fixture must have installed precedence above bundled")
	}
	for _, tc := range []struct {
		name        string
		order       []plugin.DiscoveredPlugin
		trust       capability.Trust
		sovereignty string
	}{
		{"bundled_then_installed", []plugin.DiscoveredPlugin{bundled, installed}, capability.TrustCloud, "CLOUD"},
		{"installed_then_bundled", []plugin.DiscoveredPlugin{installed, bundled}, capability.TrustCloud, "CLOUD"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reg := capability.New()
			pm := plugin.NewPluginManager()
			for _, dp := range tc.order {
				pm.LoadDiscoveredWithTransport(dp, nil)
			}
			if err := activateByManifest(pm, coreplugin.NewConfigSnapshot(nil, nil), reg); err != nil {
				t.Fatal(err)
			}
			last := installed.Manifest
			decl := last.Components.Get(last.Components.Names()[0]).Capabilities[0]
			want := capability.Capability{Name: decl.Name, Category: decl.Category, Trust: tc.trust, Source: last.Name, Label: decl.Label, Component: "storage", DiscoverySource: installed.Source, SourceRank: plugin.PluginSourceRank(installed.Source)}
			all := reg.All()
			if len(all) != 1 || all[0] != want || reg.Sovereignty() != tc.sovereignty {
				t.Fatalf("registration must keep precedence winner metadata: got=%+v sovereignty=%s want=%+v/%s", all, reg.Sovereignty(), want, tc.sovereignty)
			}
		})
	}
}

func TestManifestCapabilitySnapshotReloadAndConflict(t *testing.T) {
	pm := plugin.NewPluginManager()
	reg := capability.New()
	reg.Register(capability.Capability{Name: "host:opaque", Source: "host"})
	local := &plugin.Manifest{Name: "local-provider", Components: plugin.NewComponentMap(map[string]*plugin.Component{"tools": {Enabled: true, Capabilities: []plugin.CapabilityDecl{{Name: "opaque:inspect", Trust: "local", Label: "local"}}}})}
	remote := &plugin.Manifest{Name: "installed-provider", Components: plugin.NewComponentMap(map[string]*plugin.Component{"storage": {Enabled: true, Capabilities: []plugin.CapabilityDecl{{Name: "opaque:inspect", Trust: "cloud", Label: "installed"}}}})}
	pm.LoadDiscoveredWithTransport(plugin.DiscoveredPlugin{Source: plugin.SourceBundled, Manifest: local}, nil)
	pm.LoadDiscoveredWithTransport(plugin.DiscoveredPlugin{Source: plugin.SourceInstalled, Manifest: remote}, nil)
	cfg := coreplugin.NewConfigSnapshot(nil, nil)
	if err := activateByManifest(pm, cfg, reg); err != nil {
		t.Fatal(err)
	}
	for _, c := range reg.All() {
		if c.Name == "opaque:inspect" && (c.Source != remote.Name || c.Label != "installed" || c.Trust != capability.TrustCloud || c.SourceRank != plugin.PluginSourceRank(plugin.SourceInstalled)) {
			t.Fatalf("snapshot winner metadata: %+v", c)
		}
	}
	remote.Components.Get("storage").Enabled = false
	if err := activateByManifest(pm, cfg, reg); err != nil {
		t.Fatal(err)
	}
	if reg.Sovereignty() != "LOCAL" || !reg.Has("host:opaque") || !reg.Has("opaque:inspect") {
		t.Fatalf("reload retained stale winner or lost host: %+v", reg.All())
	}
	comp := local.Components.Get("tools")
	comp.Capabilities = append(comp.Capabilities, plugin.CapabilityDecl{Name: "opaque:inspect", Trust: "cloud", Label: "conflicting"})
	if err := activateByManifest(pm, cfg, reg); err == nil {
		t.Fatal("conflicting manifest capability was not refused")
	}
	if reg.Sovereignty() != "LOCAL" {
		t.Fatal("partial conflicted snapshot published")
	}
}

func TestManifestCapabilitiesIgnoreConflictingEmptyNames(t *testing.T) {
	reg := capability.New()
	pm := plugin.NewPluginManager()
	pm.LoadEmbeddedWithTransport(&plugin.Manifest{
		Name: "provider", Components: plugin.NewComponentMap(map[string]*plugin.Component{
			"tools": {Enabled: true, Capabilities: []plugin.CapabilityDecl{
				{Name: "", Trust: "local"}, {Name: "", Trust: "cloud"}, {Name: "opaque", Trust: "local"},
			}},
		}),
	}, nil)
	if err := activateByManifest(pm, coreplugin.NewConfigSnapshot(nil, nil), reg); err != nil {
		t.Fatalf("empty names must be skipped before conflict checks: %v", err)
	}
	if got := reg.All(); len(got) != 1 || got[0].Name != "opaque" {
		t.Fatalf("valid declaration lost: %+v", got)
	}
}
