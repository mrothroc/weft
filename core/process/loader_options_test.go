package process

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// Canonical loader tests for LoadOptions/LoadWithOptions. All fixtures use
// neutral workflow vocabulary (core purity hard gate).
const (
	coreFixturePluginName  = "core-fixture-plugin"
	coreFixtureProcessName = "conveyor-belt"
)

func coreFixtureProcessYAML() []byte {
	return []byte(`process:
  name: conveyor-belt
  version: "1.0"
  description: "Neutral explicit-provider fixture"

states:
  - name: loading
  - name: moving
    executor_action: execute
  - name: unloaded
    terminal: true
    terminal_kind: success

initial: loading

transitions:
  - from: loading
    to: [moving]
  - from: moving
    to: [unloaded, loading]

universal_transitions: []
gate_bindings: []
preconditions: []
gates: {}
hints: {}
params:
  claim_timeout: 10m
  max_attempts: 2
  poison_task_escalation: false
`)
}

func coreFixtureProvider() ProcessProvider {
	return NewProcessProviderFromMap(map[string][]byte{
		coreFixtureProcessName: coreFixtureProcessYAML(),
	})
}

// TestLoadWithOptions_ExplicitProviderResolves covers Tier 3: with a non-nil
// explicit provider, a workflow resolves by name.
func TestLoadWithOptions_ExplicitProviderResolves(t *testing.T) {
	root := t.TempDir()

	def, err := LoadWithOptions(context.Background(), root, coreFixtureProcessName, coreFixtureProvider(), LoadOptions{})
	if err != nil {
		t.Fatalf("LoadWithOptions(%q) via explicit provider failed: %v", coreFixtureProcessName, err)
	}
	if def.Name != coreFixtureProcessName {
		t.Fatalf("expected process name %q, got %q", coreFixtureProcessName, def.Name)
	}
	if def.Initial != "loading" {
		t.Fatalf("expected initial state 'loading', got %q", def.Initial)
	}
}

// TestLoadWithOptions_DefaultFallbackImmuneToDisabled verifies the embedded
// Tier-4 "default" fallback is unaffected by disabled owners.
func TestLoadWithOptions_DefaultFallbackImmuneToDisabled(t *testing.T) {
	root := t.TempDir()
	disabled := map[string]struct{}{coreFixturePluginName: {}}

	def, err := LoadWithOptions(context.Background(), root, "default", nil, LoadOptions{Disabled: disabled})
	if err != nil {
		t.Fatalf("LoadWithOptions(default) with %q disabled should succeed: %v", coreFixturePluginName, err)
	}
	if def.Name != "default" {
		t.Fatalf("expected process name 'default', got %q", def.Name)
	}
}

// TestLoadWithOptions_ExplicitProviderParsesSuppliedWorkflow verifies the
// explicit provider's YAML content is what the loader parses for the requested
// provider key.
func TestLoadWithOptions_ExplicitProviderParsesSuppliedWorkflow(t *testing.T) {
	root := t.TempDir()

	provider := NewProcessProviderFromMap(map[string][]byte{
		coreFixtureProcessName: genericProviderWorkflow(t),
	})

	def, err := LoadWithOptions(context.Background(), root, coreFixtureProcessName, provider, LoadOptions{})
	if err != nil {
		t.Fatalf("LoadWithOptions(%q) with explicit provider failed: %v", coreFixtureProcessName, err)
	}
	if def.Name != "plugin-process" {
		t.Fatalf("expected explicit provider to win Tier-3, got process name %q", def.Name)
	}
}

// TestLoadWithOptions_LegacyBooleanProcessName covers the boolean-as-string
// config artifacts from older versions where "process" was a toggle: both
// "true" and "false" resolve the core default workflow instead of erroring.
func TestLoadWithOptions_LegacyBooleanProcessName(t *testing.T) {
	for _, legacy := range []string{"true", "false"} {
		t.Run(legacy, func(t *testing.T) {
			root := t.TempDir()

			def, err := LoadWithOptions(context.Background(), root, legacy, nil, LoadOptions{})
			if err != nil {
				t.Fatalf("LoadWithOptions(%q) should resolve default: %v", legacy, err)
			}
			if def.Name != "default" {
				t.Fatalf("expected process name 'default' for legacy %q, got %q", legacy, def.Name)
			}
		})
	}
}

// TestLoadWithProvider_LegacyBooleanProcessName verifies the legacy
// normalization also applies through the LoadWithProvider entry point (used
// by core/worker's workflow process resolution).
func TestLoadWithProvider_LegacyBooleanProcessName(t *testing.T) {
	root := t.TempDir()

	def, err := LoadWithProvider(context.Background(), root, "true", nil)
	if err != nil {
		t.Fatalf("LoadWithProvider(\"true\") should resolve default: %v", err)
	}
	if def.Name != "default" {
		t.Fatalf("expected process name 'default', got %q", def.Name)
	}
}

// TestLoadWithProvider_EqualsZeroValueOptions verifies LoadWithProvider is
// exactly LoadWithOptions with zero-value options on the explicit-provider path.
func TestLoadWithProvider_EqualsZeroValueOptions(t *testing.T) {
	root := t.TempDir()
	provider := coreFixtureProvider()

	viaProvider, err := LoadWithProvider(context.Background(), root, coreFixtureProcessName, provider)
	if err != nil {
		t.Fatalf("LoadWithProvider(%q) failed: %v", coreFixtureProcessName, err)
	}
	viaOptions, err := LoadWithOptions(context.Background(), root, coreFixtureProcessName, provider, LoadOptions{})
	if err != nil {
		t.Fatalf("LoadWithOptions(%q) failed: %v", coreFixtureProcessName, err)
	}
	if viaProvider.Name != viaOptions.Name || len(viaProvider.States) != len(viaOptions.States) {
		t.Fatalf("LoadWithProvider and zero-value LoadWithOptions diverged: %q/%d states vs %q/%d states",
			viaProvider.Name, len(viaProvider.States), viaOptions.Name, len(viaOptions.States))
	}
}

// TestLoaderWorkflowsDefaultYAML_Tier2 covers the Tier-2 user-editable
// .weft/workflows/default.yaml file: it wins over config names, explicit
// providers (only .weft/process.yaml outranks it).
func TestLoaderWorkflowsDefaultYAML_Tier2(t *testing.T) {
	root := t.TempDir()
	workflowsDir := filepath.Join(root, ".weft", "workflows")
	if err := os.MkdirAll(workflowsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	yaml := `process:
  name: workshop-floor
  version: "1.0"
  description: "User-edited tier-2 workflow"

states:
  - name: open
  - name: done
    terminal: true
    terminal_kind: success

initial: open

transitions:
  - from: open
    to: [done]

universal_transitions: []
gate_bindings: []
preconditions: []
gates: {}
hints: {}
params:
  claim_timeout: 10m
  max_attempts: 2
  poison_task_escalation: false
`
	if err := os.WriteFile(filepath.Join(workflowsDir, "default.yaml"), []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}

	def, err := LoadWithOptions(context.Background(), root, coreFixtureProcessName, coreFixtureProvider(), LoadOptions{})
	if err != nil {
		t.Fatalf("LoadWithOptions with tier-2 workflow file failed: %v", err)
	}
	if def.Name != "workshop-floor" {
		t.Fatalf("expected tier-2 workflow file to win, got process name %q", def.Name)
	}
}

// TestUniqueSortedNames verifies dedup, ascending sort, and empty-string
// filtering of aggregated pattern name lists.
func TestUniqueSortedNames(t *testing.T) {
	names := []string{"gamma", "", "alpha", "gamma", "beta", "alpha", ""}
	want := []string{"alpha", "beta", "gamma"}

	got := UniqueSortedNames(names)
	if len(got) != len(want) {
		t.Fatalf("UniqueSortedNames() returned %d names, want %d: %v", len(got), len(want), got)
	}
	for i, name := range want {
		if got[i] != name {
			t.Fatalf("UniqueSortedNames()[%d] = %q, want %q (full=%v)", i, got[i], name, got)
		}
	}
}
