package pluginruntime

import (
	"context"
	"fmt"
	"strings"
	"testing"

	coregate "wefthq.dev/weft/core/gate"
	coreresult "wefthq.dev/weft/core/result"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/process"
)

func TestRegisterGateRegistryInitializerIgnoresInvalidInputs(t *testing.T) {
	restoreRuntimeInitializerState(t)

	RegisterGateRegistryInitializer("", func(*process.GateRegistry, string) error { return nil })
	RegisterGateRegistryInitializer("valid", nil)

	if len(gateRegistryInitializers) != 0 {
		t.Fatalf("gateRegistryInitializers = %d entries, want 0", len(gateRegistryInitializers))
	}
}

func TestRegisterLocalGateInitializerIgnoresInvalidInputs(t *testing.T) {
	restoreRuntimeInitializerState(t)

	RegisterLocalGateInitializer("", func(LocalGateConfig) (process.LocalGateFunc, error) {
		return nil, nil
	})
	RegisterLocalGateInitializer("valid", nil)

	if len(localGateInitializers) != 0 {
		t.Fatalf("localGateInitializers = %d entries, want 0", len(localGateInitializers))
	}
}

func TestInitRuntimeGatesNoOpForMissingInputs(t *testing.T) {
	restoreRuntimeInitializerState(t)

	pm := plugin.NewPluginManager()
	registry := process.NewGateRegistry()

	for _, tc := range []struct {
		name        string
		pm          *plugin.PluginManager
		registry    *process.GateRegistry
		processName string
	}{
		{name: "nil plugin manager", pm: nil, registry: registry, processName: "software-engineering"},
		{name: "nil registry", pm: pm, registry: nil, processName: "software-engineering"},
		{name: "empty process name", pm: pm, registry: registry, processName: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := InitRuntimeGates(tc.pm, nil, []string{"gates"}, tc.registry, tc.processName); err != nil {
				t.Fatalf("InitRuntimeGates: %v", err)
			}
		})
	}
}

func TestInitRuntimeGatesSkipsIneligiblePlugins(t *testing.T) {
	restoreRuntimeInitializerState(t)

	RegisterGateRegistryInitializer("gate-plugin", func(registry *process.GateRegistry, processName string) error {
		registry.RegisterGates("code", processName, map[string]process.GateFactory{
			"static": func() coregate.Gate { return nil },
		})
		return nil
	})

	pm := plugin.NewPluginManager()
	pm.InsertTestPlugin("disabled-plugin", testManagedPlugin("disabled-plugin", []string{"gates"}, plugin.StateActive))
	pm.InsertTestPlugin("missing-components", testManagedPlugin("missing-components", []string{"review"}, plugin.StateActive))
	pm.InsertTestPlugin("missing-initializer", testManagedPlugin("missing-initializer", []string{"gates"}, plugin.StateActive))

	registry := process.NewGateRegistry()
	if err := InitRuntimeGates(pm, map[string]struct{}{"disabled-plugin": {}}, []string{"gates"}, registry, "software-engineering"); err != nil {
		t.Fatalf("InitRuntimeGates: %v", err)
	}
	if registry.HasGate("software-engineering", "static") {
		t.Fatal("InitRuntimeGates registered gates for an ineligible plugin")
	}
}

func TestInitRuntimeGatesUsesMatchingInitializer(t *testing.T) {
	restoreRuntimeInitializerState(t)

	RegisterGateRegistryInitializer("gate-plugin", func(registry *process.GateRegistry, processName string) error {
		registry.RegisterGates("code", processName, map[string]process.GateFactory{
			"static": func() coregate.Gate { return nil },
		})
		return nil
	})

	pm := plugin.NewPluginManager()
	pm.InsertTestPlugin("gate-plugin", testManagedPlugin("gate-plugin", []string{"gates"}, plugin.StateActive))

	registry := process.NewGateRegistry()
	if err := InitRuntimeGates(pm, nil, []string{"gates"}, registry, "software-engineering"); err != nil {
		t.Fatalf("InitRuntimeGates: %v", err)
	}
	if !registry.HasGate("software-engineering", "static") {
		t.Fatal("InitRuntimeGates did not register gates from matching plugin")
	}
}

func TestInitRuntimeGatesWrapsInitializerErrors(t *testing.T) {
	restoreRuntimeInitializerState(t)

	RegisterGateRegistryInitializer("gate-plugin", func(*process.GateRegistry, string) error {
		return fmt.Errorf("boom")
	})

	pm := plugin.NewPluginManager()
	pm.InsertTestPlugin("gate-plugin", testManagedPlugin("gate-plugin", []string{"gates"}, plugin.StateActive))

	err := InitRuntimeGates(pm, nil, []string{"gates"}, process.NewGateRegistry(), "software-engineering")
	if err == nil {
		t.Fatal("InitRuntimeGates returned nil error")
	}
	if !strings.Contains(err.Error(), `init runtime gates for "gate-plugin": boom`) {
		t.Fatalf("InitRuntimeGates error = %v, want wrapped initializer error", err)
	}
}

func TestInitLocalGateRunnerUsesMatchingInitializer(t *testing.T) {
	restoreRuntimeInitializerState(t)

	want := process.LocalGateFunc(func(stringCtx context.Context, gateName string, artifact any) (*coreresult.Result, bool, error) {
		return nil, false, nil
	})
	RegisterLocalGateInitializer("gate-plugin", func(cfg LocalGateConfig) (process.LocalGateFunc, error) {
		if cfg.ProjectRoot != "/workspace" {
			t.Fatalf("ProjectRoot = %q, want /workspace", cfg.ProjectRoot)
		}
		return want, nil
	})

	pm := plugin.NewPluginManager()
	pm.InsertTestPlugin("gate-plugin", testManagedPlugin("gate-plugin", []string{"gates"}, plugin.StateActive))

	got, err := InitLocalGateRunner(pm, nil, []string{"gates"}, LocalGateConfig{ProjectRoot: "/workspace"})
	if err != nil {
		t.Fatalf("InitLocalGateRunner: %v", err)
	}
	if got == nil {
		t.Fatal("InitLocalGateRunner returned nil")
	}
}

func TestInitLocalGateRunnerWrapsInitializerErrors(t *testing.T) {
	restoreRuntimeInitializerState(t)

	RegisterLocalGateInitializer("gate-plugin", func(LocalGateConfig) (process.LocalGateFunc, error) {
		return nil, fmt.Errorf("boom")
	})

	pm := plugin.NewPluginManager()
	pm.InsertTestPlugin("gate-plugin", testManagedPlugin("gate-plugin", []string{"gates"}, plugin.StateActive))

	_, err := InitLocalGateRunner(pm, nil, []string{"gates"}, LocalGateConfig{})
	if err == nil {
		t.Fatal("InitLocalGateRunner returned nil error")
	}
	if !strings.Contains(err.Error(), `init local gates for "gate-plugin": boom`) {
		t.Fatalf("InitLocalGateRunner error = %v, want wrapped initializer error", err)
	}
}

func restoreRuntimeInitializerState(t *testing.T) {
	t.Helper()

	originalGates := cloneGateRegistryInitializers(gateRegistryInitializers)
	originalLocalGates := cloneLocalGateInitializers(localGateInitializers)

	gateRegistryInitializers = map[string]GateRegistryInitializer{}
	localGateInitializers = map[string]LocalGateInitializer{}

	t.Cleanup(func() {
		gateRegistryInitializers = originalGates
		localGateInitializers = originalLocalGates
	})
}

func cloneGateRegistryInitializers(src map[string]GateRegistryInitializer) map[string]GateRegistryInitializer {
	dst := make(map[string]GateRegistryInitializer, len(src))
	for name, initializer := range src {
		dst[name] = initializer
	}
	return dst
}

func cloneLocalGateInitializers(src map[string]LocalGateInitializer) map[string]LocalGateInitializer {
	dst := make(map[string]LocalGateInitializer, len(src))
	for name, initializer := range src {
		dst[name] = initializer
	}
	return dst
}

func testManagedPlugin(name string, components []string, state plugin.PluginState) *plugin.ManagedPlugin {
	active := make(map[string]bool, len(components))
	manifestComponents := plugin.ComponentMap{}
	enabled := &plugin.Component{Enabled: true}

	for _, component := range components {
		active[component] = true
		manifestComponents.Set(component, enabled)
	}

	return &plugin.ManagedPlugin{
		Discovered: plugin.DiscoveredPlugin{
			Manifest: &plugin.Manifest{
				Name:       name,
				Components: manifestComponents,
			},
		},
		State:       state,
		ActiveComps: active,
	}
}
