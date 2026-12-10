package cli

import (
	"slices"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon"
)

func inventoryWorkerConfig() *daemon.Config {
	cfg := daemon.DefaultConfig()
	cfg.MaxConcurrent = 3
	cfg.Executors = []daemon.ExecutorDefinition{{Name: "declared", Adapter: "pi", MaxConcurrent: 2}}
	return cfg
}

func TestWorkerRegistryInventoryExcludesUndeclaredBuiltins(t *testing.T) {
	capacityLookup(t, "pi", "codex", "opencode")
	registry := mustWorkerRegistry(t, inventoryWorkerConfig(), t.TempDir(), executor.VerbosityQuiet)
	infos := registry.List()
	if len(infos) != 1 || infos[0].Name != "declared" {
		t.Errorf("automatic inventory = %v, want only declared", infos)
	}
	if _, err := registry.Get("pi"); err != nil {
		t.Fatalf("named-only built-in unavailable: %v", err)
	}
	for range 2 {
		if err := registry.AcquireSlot("declared"); err != nil {
			t.Fatal(err)
		}
	}
	defer registry.ReleaseSlot("declared")
	defer registry.ReleaseSlot("declared")
	if name, _, err := registry.FirstAvailable(); err == nil {
		t.Errorf("saturated inventory selected undeclared engine %q", name)
	}
	if !registry.AtCapacity() || len(registry.Available()) != 0 {
		t.Error("named-only capacity leaked into automatic scheduling")
	}
}

func TestWorkerInventoryPreservesConfiguredCapacity(t *testing.T) {
	capacityLookup(t, "pi", "codex", "opencode")
	for _, persistent := range []bool{false, true} {
		root := t.TempDir()
		if persistent {
			capacityCommittedRepo(t, root)
		}
		setup, err := prepareWorkerExecution(t.Context(), inventoryWorkerConfig(), root, "inventory-worker", executor.VerbosityQuiet)
		if err != nil {
			t.Fatal(err)
		}
		if setup.identity.MaxParallel != 2 || !slices.Equal(setup.identity.Engines, []string{"declared"}) {
			t.Errorf("worker capacity/advertisement expanded: %+v", setup.identity)
		}
	}
}
