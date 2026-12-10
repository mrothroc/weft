package process

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type advertisedButMissingProvider struct {
	names []string
}

func (p advertisedButMissingProvider) GetPattern(context.Context, string) ([]byte, error) {
	return nil, ErrPatternNotFound
}

func (p advertisedButMissingProvider) ListPatterns(context.Context) ([]string, error) {
	return p.names, nil
}

func genericProviderWorkflow(t *testing.T) []byte {
	t.Helper()
	return []byte(`process:
  name: plugin-process
  version: "1.0"
  description: "Provider-supplied generic process"

states:
  - name: queued
  - name: running
    executor_action: execute
  - name: done
    terminal: true
    terminal_kind: success

initial: queued

transitions:
  - from: queued
    to: [running]
  - from: running
    to: [done, queued]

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

func TestLoaderAllowsPluginOwnedGateDeclaration(t *testing.T) {
	root := t.TempDir()
	weftDir := filepath.Join(root, ".weft")
	if err := os.MkdirAll(weftDir, 0o755); err != nil {
		t.Fatal(err)
	}

	yaml := `process:
  name: plugin-gate
  version: "1.0"
  description: "Gate implementation comes from the active plugin"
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
  - transition: {from: open, to: closed}
    gate: verification
    auto: true
preconditions: []
gates:
  verification: {}
hints: {}
params:
  claim_timeout: 10m
  max_attempts: 1
  poison_task_escalation: false
`
	if err := os.WriteFile(filepath.Join(weftDir, "process.yaml"), []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}

	def, err := Load(context.Background(), root, "")
	if err != nil {
		t.Fatalf("empty plugin-owned gate declaration rejected: %v", err)
	}
	if _, ok := def.Gates["verification"]; !ok {
		t.Fatal("loaded process omitted verification gate declaration")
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

func TestLoaderConfigProcessName_PluginProvidedWorkflow(t *testing.T) {
	// Tier 3: No custom file, config references a plugin-provided workflow.
	root := t.TempDir()
	provider := NewProcessProviderFromMap(map[string][]byte{
		"plugin-process": genericProviderWorkflow(t),
	})

	def, err := LoadWithProvider(context.Background(), root, "plugin-process", provider)
	if err != nil {
		t.Fatalf("Load with configProcessName='plugin-process' failed: %v", err)
	}
	if def.Name != "plugin-process" {
		t.Fatalf("expected process name 'plugin-process', got %q", def.Name)
	}
	if def.Initial != "queued" {
		t.Fatalf("expected initial state 'queued', got %q", def.Initial)
	}
	if len(def.States) != 3 {
		t.Fatalf("expected 3 states, got %d", len(def.States))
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

func TestLoadWithProvider_AdvertisedProcessMustBeServed(t *testing.T) {
	const resolvedName = "software-engineering"
	provider := advertisedButMissingProvider{names: []string{resolvedName}}

	_, err := LoadWithProvider(context.Background(), t.TempDir(), resolvedName, provider)
	if err == nil {
		t.Fatal("LoadWithProvider returned nil error for an advertised process that was not served")
	}
	if !errors.Is(err, ErrProviderAdvertisedNotServed) {
		t.Fatalf("LoadWithProvider error = %v, want ErrProviderAdvertisedNotServed", err)
	}
	if strings.Contains(err.Error(), "unknown bundled process") {
		t.Fatalf("provider contract violation was mislabeled as an unknown bundled process: %v", err)
	}

	message := err.Error()
	callsResolvedNameUnknown := strings.Contains(message, fmt.Sprintf("load process %q: unknown", resolvedName))
	listsResolvedNameAvailable := false
	if marker := strings.Index(message, "available: "); marker >= 0 {
		available := strings.TrimSuffix(message[marker+len("available: "):], ")")
		for _, name := range strings.Split(available, ", ") {
			if name == resolvedName {
				listsResolvedNameAvailable = true
				break
			}
		}
	}
	if callsResolvedNameUnknown && listsResolvedNameAvailable {
		t.Fatalf("error must not call %q unknown while also listing it as available: %v", resolvedName, err)
	}
}

func TestNewProcessProviderFromMap_ListedPatternsAreServable(t *testing.T) {
	provider := NewProcessProviderFromMap(map[string][]byte{
		"alpha": []byte("alpha process"),
		"beta":  []byte("beta process"),
	})

	names, err := provider.ListPatterns(context.Background())
	if err != nil {
		t.Fatalf("ListPatterns: %v", err)
	}
	for _, name := range names {
		if _, err := provider.GetPattern(context.Background(), name); err != nil {
			t.Errorf("GetPattern(%q), listed by the same provider: %v", name, err)
		}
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

	// Even though configProcessName references a plugin workflow, the custom file wins.
	provider := NewProcessProviderFromMap(map[string][]byte{
		"plugin-process": genericProviderWorkflow(t),
	})
	def, err := LoadWithProvider(context.Background(), root, "plugin-process", provider)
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

func TestRejectUnsupportedProjectGateBodiesStableOrder(t *testing.T) {
	data := []byte(`gates:
  zebra:
    threshold: 0.7
  alpha:
    threshold: 0.8
  aardvark: {}
`)
	want := `load process "test.yaml": gate "alpha" contains unsupported declarative configuration (threshold); gate implementations are plugin-owned, so declare it as "alpha: {}" and bind that runtime gate name instead`
	// Map iteration order must not determine which offending gate is reported.
	for i := 0; i < 100; i++ {
		err := RejectUnsupportedProjectGateBodies(data, "test.yaml")
		if err == nil || err.Error() != want {
			t.Fatalf("iteration %d: got %v, want %s", i, err, want)
		}
	}
}

func TestLoadProjectWorkflowFile(t *testing.T) {
	for _, tc := range []struct {
		name               string
		tier1, tier2, body bool
		wantTier           int
	}{
		{name: "absent"},
		{name: "tier1", tier1: true, wantTier: 1},
		{name: "tier2", tier2: true, wantTier: 2},
		{name: "tier1_wins", tier1: true, tier2: true, wantTier: 1},
		{name: "tier1_body_rejected", tier1: true, tier2: true, body: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			data := append([]byte("# preserve this comment\n\n"), genericProviderWorkflow(t)...)
			if tc.body {
				data = []byte(strings.Replace(string(data), "gates: {}", "gates:\n  judge: {command: forbidden}", 1))
			}
			paths := []string{filepath.Join(root, ".weft", "process.yaml"), filepath.Join(root, ".weft", "workflows", "default.yaml")}
			for i, present := range []bool{tc.tier1, tc.tier2} {
				if !present {
					continue
				}
				if err := os.MkdirAll(filepath.Dir(paths[i]), 0700); err != nil {
					t.Fatal(err)
				}
				content := data
				if i == 1 {
					content = append([]byte("# tier two\n"), data...)
				}
				if err := os.WriteFile(paths[i], content, 0600); err != nil {
					t.Fatal(err)
				}
			}
			got, err := LoadProjectWorkflowFile(root)
			if tc.body {
				if err == nil || !strings.Contains(err.Error(), "unsupported declarative configuration") {
					t.Fatalf("expected body rejection, got %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if tc.wantTier == 0 {
				if got != nil {
					t.Fatalf("expected no file, got %+v", got)
				}
				return
			}
			want, err := os.ReadFile(paths[tc.wantTier-1])
			if err != nil {
				t.Fatal(err)
			}
			if got == nil || got.Tier != tc.wantTier || got.Path != paths[tc.wantTier-1] || string(got.Data) != string(want) || got.Definition.Name != "plugin-process" {
				t.Fatalf("file mismatch: %+v", got)
			}
			loaded, err := Load(context.Background(), root, "ignored")
			if err != nil || loaded.Name != got.Definition.Name {
				t.Fatalf("Load disagrees: %+v, %v", loaded, err)
			}
		})
	}
}

func TestLoadProjectWorkflowFileFailsClosed(t *testing.T) {
	for _, malformed := range []bool{false, true} {
		t.Run(fmt.Sprintf("malformed=%t", malformed), func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, ".weft", "process.yaml")
			fallback := filepath.Join(root, ".weft", "workflows", "default.yaml")
			if err := os.MkdirAll(filepath.Dir(fallback), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(fallback, genericProviderWorkflow(t), 0600); err != nil {
				t.Fatal(err)
			}
			if malformed {
				if err := os.WriteFile(path, []byte("process: ["), 0600); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := os.Mkdir(path, 0700); err != nil {
					t.Fatal(err)
				}
			}
			file, err := LoadProjectWorkflowFile(root)
			if file != nil || err == nil || !strings.Contains(err.Error(), path) {
				t.Fatalf("expected tier-1 refusal, got %+v %v", file, err)
			}
		})
	}
}

// TestLoadProjectWorkflowFileReportsLocation pins the typed refusal a caller
// needs to tell a broken project workflow file apart from an absent one.
func TestLoadProjectWorkflowFileReportsLocation(t *testing.T) {
	for _, tc := range []struct {
		name, body, problem string
		line                int
	}{
		{name: "duplicate_key", body: "process: {name: a}\ninitial: x\ninitial: y\n", line: 3, problem: `mapping key "initial" already defined at line 2`},
		{name: "malformed", body: "process:\n  name: a\n states: x\n", line: 2, problem: "did not find expected key"},
		{name: "no_line", body: "process: {name: a}\n", problem: "process definition: missing initial state"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, ".weft", "process.yaml")
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(tc.body), 0600); err != nil {
				t.Fatal(err)
			}
			_, err := LoadProjectWorkflowFile(root)
			var fileErr *ProjectWorkflowFileError
			if !errors.As(err, &fileErr) {
				t.Fatalf("want *ProjectWorkflowFileError, got %T %v", err, err)
			}
			if fileErr.Path != path || fileErr.Line != tc.line || fileErr.Problem != tc.problem {
				t.Fatalf("got path=%q line=%d problem=%q; want %q %d %q", fileErr.Path, fileErr.Line, fileErr.Problem, path, tc.line, tc.problem)
			}
			// The loader's established message is unchanged for every other caller.
			if want := fmt.Sprintf("load process %q: ", path); !strings.HasPrefix(err.Error(), want) {
				t.Fatalf("error %q lost the %q prefix", err, want)
			}
		})
	}
}
