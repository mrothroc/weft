package process

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoaderDefaultProcess(t *testing.T) {
	// Load with a project root that has no .weft/process.yaml — should return default.
	root := t.TempDir()

	def, err := Load(context.Background(), root, "")
	if err != nil {
		t.Fatalf("Load with no custom process.yaml failed: %v", err)
	}
	if def.Name != "default" {
		t.Fatalf("expected default process name, got %q", def.Name)
	}
	if def.Initial != "todo" {
		t.Fatalf("expected initial state 'todo', got %q", def.Initial)
	}
	if len(def.States) != 4 {
		t.Fatalf("expected 4 states, got %d", len(def.States))
	}
	// Verify terminal states exist.
	if !def.States["completed"].Terminal {
		t.Fatal("expected 'completed' to be terminal")
	}
	if !def.States["cancelled"].Terminal {
		t.Fatal("expected 'cancelled' to be terminal")
	}
}

func TestLoaderCustomProcessYAML(t *testing.T) {
	root := t.TempDir()
	weftDir := filepath.Join(root, ".weft")
	if err := os.MkdirAll(weftDir, 0o755); err != nil {
		t.Fatal(err)
	}

	yaml := `process:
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
`
	if err := os.WriteFile(filepath.Join(weftDir, "process.yaml"), []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}

	def, err := Load(context.Background(), root, "")
	if err != nil {
		t.Fatalf("Load with custom process.yaml failed: %v", err)
	}
	if def.Name != "custom" {
		t.Fatalf("expected process name 'custom', got %q", def.Name)
	}
	if def.Initial != "open" {
		t.Fatalf("expected initial state 'open', got %q", def.Initial)
	}
	if len(def.States) != 2 {
		t.Fatalf("expected 2 states, got %d", len(def.States))
	}
}

func TestLoaderInvalidYAML(t *testing.T) {
	root := t.TempDir()
	weftDir := filepath.Join(root, ".weft")
	if err := os.MkdirAll(weftDir, 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(weftDir, "process.yaml"), []byte("{{not yaml"), 0o644); err != nil {
		t.Fatal(err)
	}

	_, err := Load(context.Background(), root, "")
	if err == nil {
		t.Fatal("expected error for invalid YAML, got nil")
	}
	if !strings.Contains(err.Error(), "invalid YAML") {
		t.Fatalf("expected 'invalid YAML' in error, got: %v", err)
	}
}

func TestLoaderUnknownStateInTransition(t *testing.T) {
	root := t.TempDir()
	weftDir := filepath.Join(root, ".weft")
	if err := os.MkdirAll(weftDir, 0o755); err != nil {
		t.Fatal(err)
	}

	yaml := `process:
  name: bad-transition
  version: "1.0"
  description: "Unknown state in transition"

states:
  - name: open
  - name: closed
    terminal: true
    terminal_kind: success

initial: open

transitions:
  - from: open
    to: [closed, nonexistent]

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

	_, err := Load(context.Background(), root, "")
	if err == nil {
		t.Fatal("expected validation error for unknown state in transition, got nil")
	}
	if !strings.Contains(err.Error(), "undeclared state") {
		t.Fatalf("expected 'undeclared state' in error, got: %v", err)
	}
	if !strings.Contains(err.Error(), "nonexistent") {
		t.Fatalf("expected 'nonexistent' in error, got: %v", err)
	}
}

func TestLoaderOrphanState(t *testing.T) {
	root := t.TempDir()
	weftDir := filepath.Join(root, ".weft")
	if err := os.MkdirAll(weftDir, 0o755); err != nil {
		t.Fatal(err)
	}

	yaml := `process:
  name: orphan-state
  version: "1.0"
  description: "Has an orphan state"

states:
  - name: open
  - name: closed
    terminal: true
    terminal_kind: success
  - name: island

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
  max_attempts: 1
  poison_task_escalation: false
`
	if err := os.WriteFile(filepath.Join(weftDir, "process.yaml"), []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}

	_, err := Load(context.Background(), root, "")
	if err == nil {
		t.Fatal("expected validation error for orphan state, got nil")
	}
	if !strings.Contains(err.Error(), "orphan state") {
		t.Fatalf("expected 'orphan state' in error, got: %v", err)
	}
	if !strings.Contains(err.Error(), "island") {
		t.Fatalf("expected 'island' in error, got: %v", err)
	}
}

func TestLoaderNoTerminalState(t *testing.T) {
	root := t.TempDir()
	weftDir := filepath.Join(root, ".weft")
	if err := os.MkdirAll(weftDir, 0o755); err != nil {
		t.Fatal(err)
	}

	yaml := `process:
  name: no-terminal
  version: "1.0"
  description: "No terminal states"

states:
  - name: open
  - name: working

initial: open

transitions:
  - from: open
    to: [working]
  - from: working
    to: [open]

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

	_, err := Load(context.Background(), root, "")
	if err == nil {
		t.Fatal("expected validation error for no terminal state, got nil")
	}
	if !strings.Contains(err.Error(), "no terminal state") {
		t.Fatalf("expected 'no terminal state' in error, got: %v", err)
	}
}

func TestLoaderGateDimensionSumInvalid(t *testing.T) {
	root := t.TempDir()
	weftDir := filepath.Join(root, ".weft")
	if err := os.MkdirAll(weftDir, 0o755); err != nil {
		t.Fatal(err)
	}

	yaml := `process:
  name: bad-gate
  version: "1.0"
  description: "Gate dimensions don't sum to 1.0"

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

gates:
  quality:
    deterministic: []
    stochastic: []
    dimensions:
      correctness: 0.5
      completeness: 0.3
    threshold: 0.7

hints: {}
params:
  claim_timeout: 10m
  max_attempts: 1
  poison_task_escalation: false
`
	if err := os.WriteFile(filepath.Join(weftDir, "process.yaml"), []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}

	_, err := Load(context.Background(), root, "")
	if err == nil {
		t.Fatal("expected validation error for gate dimension sum, got nil")
	}
	if !strings.Contains(err.Error(), "dimensions sum") {
		t.Fatalf("expected 'dimensions sum' in error, got: %v", err)
	}
}

func TestLoaderRejectsUnwiredDeclarativeGateBody(t *testing.T) {
	root := t.TempDir()
	weftDir := filepath.Join(root, ".weft")
	if err := os.MkdirAll(weftDir, 0o755); err != nil {
		t.Fatal(err)
	}

	yaml := `process:
  name: good-gate
  version: "1.0"
  description: "Gate dimensions sum to 1.0"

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

gates:
  quality:
    deterministic: []
    stochastic: []
    dimensions:
      correctness: 0.6
      completeness: 0.4
    threshold: 0.7

hints: {}
params:
  claim_timeout: 10m
  max_attempts: 1
  poison_task_escalation: false
`
	if err := os.WriteFile(filepath.Join(weftDir, "process.yaml"), []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}

	_, err := Load(context.Background(), root, "")
	if err == nil {
		t.Fatal("expected declarative gate body in .weft/process.yaml to be rejected")
	}
	if !strings.Contains(err.Error(), "unsupported declarative configuration") {
		t.Fatalf("expected unsupported gate configuration error, got: %v", err)
	}
	for _, key := range []string{"deterministic", "dimensions", "stochastic", "threshold"} {
		if !strings.Contains(err.Error(), key) {
			t.Fatalf("error %q does not name unsupported key %q", err, key)
		}
	}
}

func TestLoaderGateBindingUndeclaredGate(t *testing.T) {
	root := t.TempDir()
	weftDir := filepath.Join(root, ".weft")
	if err := os.MkdirAll(weftDir, 0o755); err != nil {
		t.Fatal(err)
	}

	yaml := `process:
  name: bad-gate-binding
  version: "1.0"
  description: "Gate binding references nonexistent gate"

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

gate_bindings:
  - transition:
      from: open
      to: closed
    gate: nonexistent_gate
    auto: false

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

	_, err := Load(context.Background(), root, "")
	if err == nil {
		t.Fatal("expected validation error for undeclared gate in binding, got nil")
	}
	if !strings.Contains(err.Error(), "undeclared gate") {
		t.Fatalf("expected 'undeclared gate' in error, got: %v", err)
	}
	if !strings.Contains(err.Error(), "nonexistent_gate") {
		t.Fatalf("expected 'nonexistent_gate' in error, got: %v", err)
	}
}

func TestLoaderConfigProcessName_SoftwareEngineering(t *testing.T) {
	// Tier 2: No custom file, config references "software-engineering".
	root := t.TempDir()
	provider := NewProcessProviderFromMap(map[string][]byte{
		"software-engineering": softwareEngineeringProcessYAML(),
	})

	def, err := LoadWithProvider(context.Background(), root, "software-engineering", provider)
	if err != nil {
		t.Fatalf("Load with configProcessName='software-engineering' failed: %v", err)
	}
	if def.Name != "software-engineering" {
		t.Fatalf("expected process name 'software-engineering', got %q", def.Name)
	}
	if def.Initial != "todo" {
		t.Fatalf("expected initial state 'todo', got %q", def.Initial)
	}
	if len(def.States) != 13 {
		t.Fatalf("expected 13 states, got %d", len(def.States))
	}
}

func TestLoaderConfigProcessName_Default(t *testing.T) {
	// Tier 2: Config explicitly references "default".
	root := t.TempDir()

	def, err := Load(context.Background(), root, "default")
	if err != nil {
		t.Fatalf("Load with configProcessName='default' failed: %v", err)
	}
	if def.Name != "default" {
		t.Fatalf("expected process name 'default', got %q", def.Name)
	}
	if len(def.States) != 4 {
		t.Fatalf("expected 4 states, got %d", len(def.States))
	}
}

func TestLoaderConfigProcessName_Unknown(t *testing.T) {
	// Tier 2: Unknown process name should error.
	root := t.TempDir()

	_, err := Load(context.Background(), root, "nonexistent-process")
	if err == nil {
		t.Fatal("expected error for unknown process name, got nil")
	}
	if !strings.Contains(err.Error(), "unknown bundled process") {
		t.Fatalf("expected 'unknown bundled process' in error, got: %v", err)
	}
}

func TestLoaderCustomFileOverridesConfigName(t *testing.T) {
	// Tier 1 (custom file) takes priority over tier 2 (config name).
	root := t.TempDir()
	weftDir := filepath.Join(root, ".weft")
	if err := os.MkdirAll(weftDir, 0o755); err != nil {
		t.Fatal(err)
	}

	yaml := `process:
  name: custom-priority
  version: "1.0"
  description: "Custom takes priority"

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

	// Even though configProcessName is "software-engineering", the custom file wins.
	provider := NewProcessProviderFromMap(map[string][]byte{
		"software-engineering": softwareEngineeringProcessYAML(),
	})
	def, err := LoadWithProvider(context.Background(), root, "software-engineering", provider)
	if err != nil {
		t.Fatalf("Load with custom file + config name failed: %v", err)
	}
	if def.Name != "custom-priority" {
		t.Fatalf("expected custom file to take priority, got process name %q", def.Name)
	}
}

func TestLoaderGateThresholdOutOfRange(t *testing.T) {
	root := t.TempDir()
	weftDir := filepath.Join(root, ".weft")
	if err := os.MkdirAll(weftDir, 0o755); err != nil {
		t.Fatal(err)
	}

	yaml := `process:
  name: bad-threshold
  version: "1.0"
  description: "Gate threshold out of range"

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

gates:
  quality:
    deterministic: []
    stochastic: []
    dimensions:
      correctness: 0.6
      completeness: 0.4
    threshold: 70.0

hints: {}
params:
  claim_timeout: 10m
  max_attempts: 1
  poison_task_escalation: false
`
	if err := os.WriteFile(filepath.Join(weftDir, "process.yaml"), []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}

	_, err := Load(context.Background(), root, "")
	if err == nil {
		t.Fatal("expected validation error for threshold out of range, got nil")
	}
	if !strings.Contains(err.Error(), "threshold") {
		t.Fatalf("expected 'threshold' in error, got: %v", err)
	}
	if !strings.Contains(err.Error(), "out of range") {
		t.Fatalf("expected 'out of range' in error, got: %v", err)
	}
}
