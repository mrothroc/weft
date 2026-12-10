package process

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/process/embedded"
)

// mockPatternProvider implements PatternProvider for testing.
type mockPatternProvider struct {
	processes map[string][]byte
}

func (m *mockPatternProvider) GetPattern(_ context.Context, name string) ([]byte, error) {
	data, ok := m.processes[name]
	if !ok {
		return nil, ErrPatternNotFound
	}
	return data, nil
}

func (m *mockPatternProvider) ListPatterns(_ context.Context) ([]string, error) {
	names := make([]string, 0, len(m.processes))
	for name := range m.processes {
		names = append(names, name)
	}
	return names, nil
}

func newMockProvider(processes map[string][]byte) PatternProvider {
	return &mockPatternProvider{processes: processes}
}

func TestPatternPluginLoading_PluginProvides(t *testing.T) {
	root := t.TempDir()
	provider := newMockProvider(map[string][]byte{
		"default":              embedded.DefaultProcessYAML,
		"software-engineering": softwareEngineeringProcessYAML(),
	})

	def, err := LoadWithProvider(context.Background(), root, "default", provider)
	if err != nil {
		t.Fatalf("LoadWithProvider failed: %v", err)
	}
	if def.Name != "default" {
		t.Fatalf("expected process name 'default', got %q", def.Name)
	}
}

func TestPatternPluginLoading_FallbackWhenNoPlugin(t *testing.T) {
	root := t.TempDir()

	def, err := LoadWithProvider(context.Background(), root, "default", nil)
	if err != nil {
		t.Fatalf("LoadWithProvider with nil provider failed: %v", err)
	}
	if def.Name != "default" {
		t.Fatalf("expected process name 'default', got %q", def.Name)
	}
}

func TestPatternPluginLoading_FallbackWhenPluginHasNoPattern(t *testing.T) {
	root := t.TempDir()

	customYAML := []byte(`process:
  name: custom
  version: "1.0"
  description: "Custom process"

states:
  - name: open
  - name: closed
    terminal: true
    terminal_kind: success

initial: open

transitions:
  - from: open
    to: [closed]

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
	provider := newMockProvider(map[string][]byte{
		"custom": customYAML,
	})

	def, err := LoadWithProvider(context.Background(), root, "default", provider)
	if err != nil {
		t.Fatalf("LoadWithProvider failed: %v", err)
	}
	if def.Name != "default" {
		t.Fatalf("expected fallback to builtin 'default', got %q", def.Name)
	}
}

func TestPatternPluginLoading_CustomFileOverridesPlugin(t *testing.T) {
	root := t.TempDir()
	weftDir := filepath.Join(root, ".weft")
	if err := os.MkdirAll(weftDir, 0o755); err != nil {
		t.Fatal(err)
	}

	yaml := `process:
  name: custom-file
  version: "1.0"
  description: "Custom file takes priority"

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
  max_attempts: 1
  poison_task_escalation: false
`
	if err := os.WriteFile(filepath.Join(weftDir, "process.yaml"), []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}

	provider := newMockProvider(map[string][]byte{
		"default": embedded.DefaultProcessYAML,
	})

	def, err := LoadWithProvider(context.Background(), root, "default", provider)
	if err != nil {
		t.Fatalf("LoadWithProvider failed: %v", err)
	}
	if def.Name != "custom-file" {
		t.Fatalf("expected custom file to take priority, got %q", def.Name)
	}
}

func TestPatternPluginLoading_CustomPluginOverridesDefault(t *testing.T) {
	root := t.TempDir()

	customDefaultYAML := []byte(`process:
  name: default
  version: "2.0"
  description: "Custom default from plugin"

states:
  - name: open
  - name: review
  - name: done
    terminal: true
    terminal_kind: success

initial: open

transitions:
  - from: open
    to: [review]
  - from: review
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
`)
	provider := newMockProvider(map[string][]byte{
		"default": customDefaultYAML,
	})

	def, err := LoadWithProvider(context.Background(), root, "default", provider)
	if err != nil {
		t.Fatalf("LoadWithProvider failed: %v", err)
	}
	if def.Name != "default" {
		t.Fatalf("expected process name 'default', got %q", def.Name)
	}
	if len(def.States) != 3 {
		t.Fatalf("expected 3 states from plugin's custom default, got %d", len(def.States))
	}
}

func TestPatternPluginLoading_NoConfigName_PluginProvidesDefault(t *testing.T) {
	root := t.TempDir()

	provider := newMockProvider(map[string][]byte{
		"default": embedded.DefaultProcessYAML,
	})

	def, err := LoadWithProvider(context.Background(), root, "", provider)
	if err != nil {
		t.Fatalf("LoadWithProvider failed: %v", err)
	}
	if def.Name != "default" {
		t.Fatalf("expected 'default', got %q", def.Name)
	}
}

func TestPatternPluginLoading_PluginReturnsInvalidYAML(t *testing.T) {
	root := t.TempDir()

	provider := newMockProvider(map[string][]byte{
		"bad": []byte("{{not yaml"),
	})

	_, err := LoadWithProvider(context.Background(), root, "bad", provider)
	if err == nil {
		t.Fatal("expected error for invalid YAML from plugin, got nil")
	}
	if !strings.Contains(err.Error(), "invalid YAML") {
		t.Fatalf("expected 'invalid YAML' in error, got: %v", err)
	}
}

func TestPatternPluginLoading_BackwardCompatible(t *testing.T) {
	root := t.TempDir()

	def, err := Load(context.Background(), root, "")
	if err != nil {
		t.Fatalf("Load (backward compat) failed: %v", err)
	}
	if def.Name != "default" {
		t.Fatalf("expected 'default', got %q", def.Name)
	}
}

func TestNewPatternProviderFromMap(t *testing.T) {
	provider := NewPatternProviderFromMap(map[string][]byte{
		"default": embedded.DefaultProcessYAML,
	})

	data, err := provider.GetPattern(context.Background(), "default")
	if err != nil {
		t.Fatalf("GetPattern failed: %v", err)
	}
	if len(data) == 0 {
		t.Fatal("expected non-empty YAML data")
	}

	_, err = provider.GetPattern(context.Background(), "nonexistent")
	if err != ErrPatternNotFound {
		t.Fatalf("expected ErrPatternNotFound, got: %v", err)
	}
}
