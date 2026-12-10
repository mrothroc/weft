package plugin

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
)

func TestPlacementManifestParity(t *testing.T) {
	for _, trust := range []string{"cloud", "local", ""} {
		providers := fmt.Sprintf(`{"daemon":{"enabled":true,"capabilities":[{"name":"placement:edge","category":"worker","trust":%q}]}}`, trust)
		_, yamlErr := ParseManifest([]byte(fmt.Sprintf(`{"name":"edge","version":"1","binary":"edge","transport":"stdio","components":%s}`, providers)))
		_, jsonErr := ParsePackageManifest([]byte(fmt.Sprintf(`{"name":"edge","version":"1","entry_point":"edge","components":%s}`, providers)))
		if (yamlErr == nil) != (trust == "cloud") || (jsonErr == nil) != (trust == "cloud") {
			t.Errorf("trust %q: YAML %v, JSON %v", trust, yamlErr, jsonErr)
		}
	}
}

func TestPlacementProviderResolution(t *testing.T) {
	root := t.TempDir()
	install := t.TempDir()
	owner := func(name, component, source, dir string, enabled bool) *ManagedPlugin {
		return &ManagedPlugin{
			Discovered: DiscoveredPlugin{Dir: dir, Source: source, Manifest: &Manifest{Name: name, Transport: "stdio", Components: NewComponentMap(map[string]*Component{
				component: {Enabled: enabled, Capabilities: []CapabilityDecl{{Name: "placement:edge", Category: "worker", Trust: "cloud"}}},
			})}},
			State: StateActive, ActiveComps: map[string]bool{component: true}, Transport: &StdioTransport{},
		}
	}
	primary := owner("primary", "daemon", SourceInstalled, install, true)
	pm := &PluginManager{plugins: map[string]*ManagedPlugin{"primary": primary}, ownership: map[string]string{"daemon": "primary"}}
	resolver := NewPlacementProviderResolver(pm, root, []DiscoveredPlugin{primary.Discovered})
	resolve := func() (ComponentBinding, error) { return resolver.Resolve("edge") }
	if binding, err := resolve(); err != nil || binding.Owner != "primary" || binding.Component != "daemon" {
		t.Fatalf("active resolution: %+v, %v", binding, err)
	}
	primary.Discovered.Manifest.Components.Get("daemon").Enabled = false
	var disabled *daemonproto.DisabledPlacementProviderError
	if _, err := resolve(); !errors.As(err, &disabled) || disabled.Reason != daemonproto.PlacementProviderInactive {
		t.Fatalf("disabled resolution: %v", err)
	}
	primary.Discovered.Manifest.Components.Get("daemon").Enabled = true
	primary.Transport = &HTTPTransport{}
	if _, err := resolve(); !errors.As(err, &disabled) || disabled.Reason != daemonproto.PlacementProviderUntrusted {
		t.Fatalf("mismatched runtime transport: %v", err)
	}
	primary.Transport = &StdioTransport{}
	delete(pm.plugins, "primary")
	if _, err := resolve(); !errors.As(err, &disabled) || disabled.Reason != daemonproto.PlacementProviderInactive {
		t.Fatalf("policy-disabled installation is still declared: %v", err)
	}
	pm.plugins["primary"] = primary

	other := owner("other", "worker", SourceUser, t.TempDir(), false)
	pm.plugins["other"] = other
	resolver = NewPlacementProviderResolver(pm, root, []DiscoveredPlugin{primary.Discovered, other.Discovered})
	if _, err := resolve(); !errors.As(err, &disabled) || disabled.Reason != daemonproto.PlacementProviderAmbiguous {
		t.Fatalf("two eligible owners must fail closed: %v", err)
	}
	other.Discovered.Source = SourceProject
	resolver = NewPlacementProviderResolver(pm, root, []DiscoveredPlugin{primary.Discovered, other.Discovered})
	if binding, err := resolve(); err != nil || binding.Owner != "primary" {
		t.Fatalf("project declaration squatted the name: %+v, %v", binding, err)
	}
	projectPlugins := filepath.Join(root, ".weft", "plugins")
	if err := os.MkdirAll(projectPlugins, 0700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(install, "linked")
	if err := os.Symlink(projectPlugins, link); err != nil {
		t.Fatal(err)
	}
	primary.Discovered.Dir = filepath.Join(link, "edge")
	if _, err := resolve(); !errors.As(err, &disabled) || disabled.Reason != daemonproto.PlacementProviderUntrusted {
		t.Fatalf("prior owner with lost trust: %v", err)
	}
	resolver = NewPlacementProviderResolver(pm, root, []DiscoveredPlugin{primary.Discovered, other.Discovered})
	var unregistered *daemonproto.UnregisteredPlacementError
	if _, err := resolve(); !errors.As(err, &unregistered) {
		t.Fatalf("untrusted declarations cannot register: %v", err)
	}
}

func TestPlacementProviderResolveForTaskOwner(t *testing.T) {
	primary := &ManagedPlugin{
		Discovered: DiscoveredPlugin{Dir: t.TempDir(), Source: SourceInstalled, Manifest: &Manifest{
			Name: "primary", Transport: "stdio", Components: NewComponentMap(map[string]*Component{
				"daemon": {Enabled: true},
				"worker": {Enabled: true, Capabilities: []CapabilityDecl{{Name: "placement:edge", Category: "worker", Trust: "cloud"}}},
			}),
		}},
		State: StateActive, ActiveComps: map[string]bool{"daemon": true, "worker": true}, Transport: &StdioTransport{},
	}
	pm := &PluginManager{plugins: map[string]*ManagedPlugin{"primary": primary}, ownership: map[string]string{"daemon": "primary", "worker": "primary"}}
	resolver := NewPlacementProviderResolver(pm, t.TempDir(), []DiscoveredPlugin{primary.Discovered})
	task := pm.ComponentBindings("daemon")[0]
	check := func(t *testing.T, task ComponentBinding, want bool) {
		t.Helper()
		binding, same, err := resolver.ResolveForTaskOwner("edge", task)
		if err != nil || binding.Owner != "primary" || binding.Component != "worker" || same != want {
			t.Fatalf("placement owner=%q component=%q same=%t err=%v, want primary/worker same=%t", binding.Owner, binding.Component, same, err, want)
		}
	}
	t.Run("same instance", func(t *testing.T) { check(t, task, true) })
	t.Run("second active owner", func(t *testing.T) {
		other := &ManagedPlugin{
			Discovered: DiscoveredPlugin{Dir: t.TempDir(), Source: SourceInstalled, Manifest: &Manifest{
				Name: "other", Transport: "stdio", Components: NewComponentMap(map[string]*Component{"daemon": {Enabled: true}}),
			}},
			State: StateActive, ActiveComps: map[string]bool{"daemon": true}, Transport: &StdioTransport{},
		}
		pm.plugins["other"] = other
		pm.ownership["daemon"] = "other"
		t.Cleanup(func() { pm.ownership["daemon"] = "primary"; delete(pm.plugins, "other") })
		check(t, pm.ComponentBindings("daemon")[0], false)
	})
	t.Run("stale task binding after reload", func(t *testing.T) {
		primary.bindingRevision++
		check(t, task, false)
		primary.bindingRevision--
	})
	// Both lookups index componentBindingsLocked(name)[0]. It appends one binding
	// per requested component unconditionally, so an unowned or unknown
	// component yields an ownerless binding, never an empty slice or a panic.
	t.Run("unowned components never index an empty slice", func(t *testing.T) {
		pm.mu.Lock()
		got := pm.componentBindingsLocked("absent", "")
		pm.mu.Unlock()
		if len(got) != 2 || got[0].Owner != "" || got[1].Owner != "" {
			t.Fatalf("componentBindingsLocked must return one ownerless binding per component: %+v", got)
		}
		unowned := ComponentBinding{Component: "absent", Owner: "primary"}
		check(t, unowned, false)
		pm.ownership["worker"] = "missing"
		t.Cleanup(func() { pm.ownership["worker"] = "primary" })
		_, _, err := resolver.ResolveForTaskOwner("edge", task)
		var disabled *daemonproto.DisabledPlacementProviderError
		if !errors.As(err, &disabled) || disabled.Reason != daemonproto.PlacementProviderInactive {
			t.Fatalf("unowned placement component must refuse as inactive, got %v", err)
		}
	})
}
