package builtins_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/builtins"
)

// TestClaudeProbeUsesInjectedBinaryResolution pins the production resolution
// boundary: the readiness probe must use the registry's injected lookPath (the
// same resolution the launch uses), never an independent PATH lookup. An
// injected lookPath that reports the engine unavailable yields Unknown without
// launching the PATH binary; a resolved lookPath runs that exact binary.
func TestClaudeProbeUsesInjectedBinaryResolution(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "launched")
	fake := filepath.Join(dir, "claude")
	script := "#!/bin/sh\nprintf 'launched\\n' >> '" + marker + "'\nprintf '%s' '{\"loggedIn\":false,\"authMethod\":\"none\"}'\nexit 1\n"
	if err := os.WriteFile(fake, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MARKER", marker)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	// Unresolvable through the injected resolution: Unknown, and the PATH
	// binary is never launched.
	unavailable := claudeRegistry(t, func(string) (string, error) { return "", errors.New("fixture unavailable") })
	state, err := claudeProbe(t, unavailable).ProbeReadiness(t.Context())
	if err != nil {
		t.Fatalf("ProbeReadiness: %v", err)
	}
	if state != executor.ReadinessUnknown {
		t.Fatalf("unresolvable engine readiness = %v, want Unknown", state)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("unresolvable engine launched the PATH binary: %v", err)
	}

	// Resolvable: the probe runs the resolved binary and maps logged-out.
	resolved := claudeRegistry(t, func(string) (string, error) { return fake, nil })
	state, err = claudeProbe(t, resolved).ProbeReadiness(t.Context())
	if err != nil {
		t.Fatalf("ProbeReadiness: %v", err)
	}
	if state != executor.ReadinessUnavailable {
		t.Fatalf("resolved engine readiness = %v, want Unavailable", state)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("resolved engine was not launched: %v", err)
	}
}

func claudeRegistry(t *testing.T, lookPath executor.LookPathFunc) *executor.ExecutorRegistry {
	t.Helper()
	registry := executor.NewExecutorRegistry()
	builtins.Register(registry, builtins.Options{Surface: builtins.SurfaceInProcess, LookPath: lookPath})
	if err := registry.LoadFromConfig([]executor.ExecutorConfig{{Name: "alias", Adapter: "claude", MaxConcurrent: 1}}); err != nil {
		t.Fatalf("LoadFromConfig: %v", err)
	}
	return registry
}

func claudeProbe(t *testing.T, registry *executor.ExecutorRegistry) executor.ReadinessProbe {
	t.Helper()
	instance, err := registry.Get("alias")
	if err != nil {
		t.Fatalf("Get(alias): %v", err)
	}
	probe, ok := instance.(executor.ReadinessProbe)
	if !ok {
		t.Fatalf("Get(alias) returned %T, which does not implement executor.ReadinessProbe", instance)
	}
	return probe
}
