package plugin

import (
	"context"
	"errors"
	"testing"

	"wefthq.dev/weft/internal/process"
)

const bundledProviderFixtureName = "widget-delivery"

func bundledProviderFixtureYAML() []byte {
	return []byte(`process:
  name: widget-delivery
  version: "1.0"
  description: "Neutral discovered-bundle fixture"

states:
  - name: queued
  - name: delivering
    executor_action: execute
  - name: delivered
    terminal: true
    terminal_kind: success

initial: queued

transitions:
  - from: queued
    to: [delivering]
  - from: delivering
    to: [delivered, queued]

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

func discoveredWorkflowFixture(t *testing.T) DiscoveredPlugin {
	t.Helper()
	const workflowPath = "workflows/widget-delivery.yaml"
	return DiscoveredPlugin{
		Manifest: &Manifest{
			Name:      "fixture-patterns",
			Version:   "0.1.0",
			Transport: "stdio",
			Binary:    "fixture-patterns",
			Components: NewComponentMap(map[string]*Component{
				"patterns": {Enabled: true},
			}),
			Bundle: &Bundle{Workflows: []BundleWorkflow{{
				Name:        bundledProviderFixtureName,
				Path:        workflowPath,
				Description: "Neutral discovered-bundle fixture",
			}}},
		},
		Source: SourceProject,
		ReadFile: func(path string) ([]byte, error) {
			if path != workflowPath {
				t.Fatalf("ReadFile path = %q, want %q", path, workflowPath)
			}
			return bundledProviderFixtureYAML(), nil
		},
	}
}

func TestNewBundledProcessProviderExcluding_DiscoveredBundleWorkflow(t *testing.T) {
	provider, err := NewBundledProcessProviderExcluding([]DiscoveredPlugin{discoveredWorkflowFixture(t)}, nil)
	if err != nil {
		t.Fatalf("NewBundledProcessProviderExcluding: %v", err)
	}
	if provider == nil {
		t.Fatal("expected non-nil provider")
	}

	data, err := provider.GetPattern(context.Background(), bundledProviderFixtureName)
	if err != nil {
		t.Fatalf("GetPattern(%q): %v", bundledProviderFixtureName, err)
	}
	def, err := process.ParseAndValidate(data, bundledProviderFixtureName)
	if err != nil {
		t.Fatalf("ParseAndValidate(%q): %v", bundledProviderFixtureName, err)
	}
	if def.Name != bundledProviderFixtureName {
		t.Fatalf("def.Name = %q, want %q", def.Name, bundledProviderFixtureName)
	}
}

func TestNewBundledProcessProviderExcluding_DisabledPluginContributesNothing(t *testing.T) {
	disabled := map[string]struct{}{"fixture-patterns": {}}
	provider, err := NewBundledProcessProviderExcluding([]DiscoveredPlugin{discoveredWorkflowFixture(t)}, disabled)
	if err != nil {
		t.Fatalf("NewBundledProcessProviderExcluding: %v", err)
	}
	if provider == nil {
		return
	}

	_, err = provider.GetPattern(context.Background(), bundledProviderFixtureName)
	if !errors.Is(err, process.ErrPatternNotFound) {
		t.Fatalf("GetPattern(%q) err = %v, want ErrPatternNotFound", bundledProviderFixtureName, err)
	}
}
