package daemon

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode"
)

func TestDaemonConfig_DefaultConfig(t *testing.T) {
	cfg := DefaultConfig()

	if cfg.MaxConcurrent != 3 {
		t.Errorf("MaxConcurrent: got %d, want 3", cfg.MaxConcurrent)
	}
	if cfg.DispatchInterval != 10*time.Second {
		t.Errorf("DispatchInterval: got %v, want 10s", cfg.DispatchInterval)
	}
	if cfg.SessionTimeout != 30*time.Minute {
		t.Errorf("SessionTimeout: got %v, want 30m", cfg.SessionTimeout)
	}
	if cfg.DrainTimeout != 60*time.Second {
		t.Errorf("DrainTimeout: got %v, want 60s", cfg.DrainTimeout)
	}
	if len(cfg.Executors) != 1 {
		t.Fatalf("Executors: got %d, want 1 default executor", len(cfg.Executors))
	}
	exec := cfg.Executors[0]
	if exec.Name != "claude" {
		t.Errorf("default executor name: got %q, want %q", exec.Name, "claude")
	}
	if exec.Adapter != "claude" {
		t.Errorf("default executor adapter: got %q, want %q", exec.Adapter, "claude")
	}
	// The default model is asserted by its FORM, not by a literal, in
	// TestDaemonConfig_DefaultModelIsAWellFormedModelName below. Pinning an
	// exact id here is what let a dead snapshot ship green.
	if exec.MaxConcurrent != 2 {
		t.Errorf("default executor max_concurrent: got %d, want 2", exec.MaxConcurrent)
	}
	if !cfg.Notifications.Desktop {
		t.Error("default notifications.desktop: got false, want true")
	}
}

// TestDaemonConfig_DefaultModelIsAWellFormedModelName asserts the FORM of every
// configured default model rather than its literal value.
//
// WHY NOT A LITERAL. This test previously asserted exec.Model equals an exact
// string. That asserts immutability, not correctness: it stays green while the
// id is dead at the provider, which is precisely how claude-sonnet-4-20250514
// shipped and stayed green. A property that survives provider catalog changes is
// the correct assertion here.
//
// WHAT "WELL-FORMED" MEANS. The model value is passed to the executor as a single
// argv word after --model. These four properties are the ways a model NAME can be
// unusable at that boundary, and all four are decidable offline:
//
//  1. non-empty      — an empty model makes the adapter omit --model entirely and
//     the CLI's own default silently takes over (undetected config drift).
//  2. trimmed        — the value is expected normalised before use.
//  3. no whitespace  — one argv word, not two.
//  4. no leading '-' — the value must not be parsed as a flag.
//
// WHAT THIS TEST CANNOT ASSERT — READ BEFORE TRUSTING A GREEN RUN. It cannot
// reach the provider, so it CANNOT prove that any model id resolves. A pass here
// means only that the shipped default is a syntactically usable model name; it
// does NOT mean the model exists or that the operator's account can access it.
// Nothing offline can assert resolution, and this test does not pretend to.
func TestDaemonConfig_DefaultModelIsAWellFormedModelName(t *testing.T) {
	cfg := DefaultConfig()
	if len(cfg.Executors) == 0 {
		t.Fatal("DefaultConfig has no executors; nothing to check")
	}

	for i, exec := range cfg.Executors {
		model := exec.Model

		if model == "" {
			t.Errorf("executor[%d] %q: model is empty; the adapter would omit --model and silently use the CLI's own default", i, exec.Name)
			continue
		}
		if model != strings.TrimSpace(model) {
			t.Errorf("executor[%d] %q: model %q is not trimmed before use", i, exec.Name, model)
		}
		if strings.ContainsFunc(model, unicode.IsSpace) {
			t.Errorf("executor[%d] %q: model %q contains whitespace; it is passed as a single argv value", i, exec.Name, model)
		}
		if strings.HasPrefix(model, "-") {
			t.Errorf("executor[%d] %q: model %q begins with %q; it would be parsed as a flag, not a model name", i, exec.Name, model, "-")
		}
	}
}

func TestDaemonConfig_LoadConfig_FromYAML(t *testing.T) {
	dir := t.TempDir()
	weftDir := filepath.Join(dir, ".weft")
	if err := os.MkdirAll(weftDir, 0o755); err != nil {
		t.Fatal(err)
	}

	yamlContent := `max_concurrent: 5
dispatch_interval: 15s
session_timeout: 1h
drain_timeout: 2m
notifications:
  desktop: false
executors:
  - name: claude
    adapter: claude
    model: opus
    max_concurrent: 3
  - name: codex
    adapter: codex
    model: o3
    max_concurrent: 1
    sandbox: workspace-write
  - name: local-claude
    adapter: claude
    model: haiku
    max_concurrent: 1
    work_dir: /tmp/work
`
	if err := os.WriteFile(filepath.Join(weftDir, "daemon.yaml"), []byte(yamlContent), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg, err := LoadConfig(dir)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}

	if cfg.MaxConcurrent != 5 {
		t.Errorf("MaxConcurrent: got %d, want 5", cfg.MaxConcurrent)
	}
	if cfg.DispatchInterval != 15*time.Second {
		t.Errorf("DispatchInterval: got %v, want 15s", cfg.DispatchInterval)
	}
	if cfg.SessionTimeout != 1*time.Hour {
		t.Errorf("SessionTimeout: got %v, want 1h", cfg.SessionTimeout)
	}
	if cfg.DrainTimeout != 2*time.Minute {
		t.Errorf("DrainTimeout: got %v, want 2m", cfg.DrainTimeout)
	}
	if cfg.Notifications.Desktop {
		t.Error("notifications.desktop: got true, want false")
	}
	if len(cfg.Executors) != 3 {
		t.Fatalf("Executors: got %d, want 3", len(cfg.Executors))
	}

	// YAML-supplied model overrides the DefaultConfig() value: proves the
	// fixture is parsed rather than silently falling back to the default.
	claudeExec := cfg.Executors[0]
	if claudeExec.Model != "opus" {
		t.Errorf("claude model from YAML: got %q, want %q", claudeExec.Model, "opus")
	}

	// Check codex executor
	codex := cfg.Executors[1]
	if codex.Name != "codex" {
		t.Errorf("codex name: got %q", codex.Name)
	}
	if codex.Adapter != "codex" {
		t.Errorf("codex adapter: got %q", codex.Adapter)
	}
	if codex.Model != "o3" {
		t.Errorf("codex model: got %q", codex.Model)
	}
	if codex.MaxConcurrent != 1 {
		t.Errorf("codex max_concurrent: got %d", codex.MaxConcurrent)
	}
	if codex.Sandbox != "workspace-write" {
		t.Errorf("codex sandbox: got %q", codex.Sandbox)
	}

	// Check work_dir on third executor
	localClaude := cfg.Executors[2]
	if localClaude.WorkDir != "/tmp/work" {
		t.Errorf("local-claude work_dir: got %q", localClaude.WorkDir)
	}
}

func TestDaemonConfig_LoadConfig_FileNotExist(t *testing.T) {
	dir := t.TempDir()

	cfg, err := LoadConfig(dir)
	if err != nil {
		t.Fatalf("LoadConfig on missing file: %v", err)
	}

	// Should return defaults (possibly with additional executors merged
	// from the user's global ~/.weft/config.json via mergeGlobalExecutors).
	def := DefaultConfig()
	if cfg.MaxConcurrent != def.MaxConcurrent {
		t.Errorf("MaxConcurrent: got %d, want %d", cfg.MaxConcurrent, def.MaxConcurrent)
	}
	if len(cfg.Executors) < len(def.Executors) {
		t.Errorf("Executors: got %d, want at least %d", len(cfg.Executors), len(def.Executors))
	}
}

func TestDaemonConfig_Validate_Valid(t *testing.T) {
	cfg := DefaultConfig()
	if err := cfg.Validate(); err != nil {
		t.Errorf("default config should be valid: %v", err)
	}
}

func TestDaemonConfig_Validate_MaxConcurrentZero(t *testing.T) {
	cfg := DefaultConfig()
	cfg.MaxConcurrent = 0

	err := cfg.Validate()
	if err == nil {
		t.Fatal("expected error for max_concurrent=0")
	}
	if !strings.Contains(err.Error(), "max_concurrent") {
		t.Errorf("error should mention max_concurrent: %v", err)
	}
}

func TestDaemonConfig_Validate_MaxConcurrentNegative(t *testing.T) {
	cfg := DefaultConfig()
	cfg.MaxConcurrent = -1

	err := cfg.Validate()
	if err == nil {
		t.Fatal("expected error for max_concurrent=-1")
	}
}

func TestDaemonConfig_Validate_NoExecutors(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Executors = nil

	err := cfg.Validate()
	if err == nil {
		t.Fatal("expected error for empty executors")
	}
	if !strings.Contains(err.Error(), "executor") {
		t.Errorf("error should mention executor: %v", err)
	}
}

func TestDaemonConfig_Validate_ExecutorMissingName(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Executors = []ExecutorDefinition{{Adapter: "claude", MaxConcurrent: 1}}

	err := cfg.Validate()
	if err == nil {
		t.Fatal("expected error for executor missing name")
	}
	if !strings.Contains(err.Error(), "name") {
		t.Errorf("error should mention name: %v", err)
	}
}

func TestDaemonConfig_Validate_ExecutorMissingAdapter(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Executors = []ExecutorDefinition{{Name: "test", MaxConcurrent: 1}}

	err := cfg.Validate()
	if err == nil {
		t.Fatal("expected error for executor missing adapter")
	}
	if !strings.Contains(err.Error(), "adapter") {
		t.Errorf("error should mention adapter: %v", err)
	}
}

func TestDaemonConfig_Validate_ExecutorMaxConcurrentZero(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Executors = []ExecutorDefinition{{Name: "test", Adapter: "claude", MaxConcurrent: 0}}

	err := cfg.Validate()
	if err == nil {
		t.Fatal("expected error for executor max_concurrent=0")
	}
	if !strings.Contains(err.Error(), "max_concurrent") {
		t.Errorf("error should mention max_concurrent: %v", err)
	}
}

func TestDaemonConfig_Validate_DuplicateExecutorNames(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Executors = []ExecutorDefinition{
		{Name: "claude", Adapter: "claude", MaxConcurrent: 1},
		{Name: "claude", Adapter: "codex", MaxConcurrent: 1},
	}

	err := cfg.Validate()
	if err == nil {
		t.Fatal("expected error for duplicate executor names")
	}
	if !strings.Contains(err.Error(), "duplicate") {
		t.Errorf("error should mention duplicate: %v", err)
	}
}

func TestDaemonConfig_Validate_DispatchIntervalZero(t *testing.T) {
	cfg := DefaultConfig()
	cfg.DispatchInterval = 0

	err := cfg.Validate()
	if err == nil {
		t.Fatal("expected error for dispatch_interval=0")
	}
}

func TestDaemonConfig_Validate_SessionTimeoutZero(t *testing.T) {
	cfg := DefaultConfig()
	cfg.SessionTimeout = 0

	err := cfg.Validate()
	if err == nil {
		t.Fatal("expected error for session_timeout=0")
	}
}

func TestDaemonConfig_DefaultExecutionTimeout(t *testing.T) {
	cfg := DefaultConfig()
	if cfg.ExecutionTimeout != 30*time.Minute {
		t.Errorf("ExecutionTimeout: got %v, want 30m", cfg.ExecutionTimeout)
	}
}

// A daemon.yaml that omits execution_timeout must keep the documented default:
// LoadConfig starts from DefaultConfig() and unmarshals over it, so an absent
// key cannot silently produce an uncapped contract.
func TestDaemonConfig_LoadConfig_AbsentExecutionTimeoutKeepsDefault(t *testing.T) {
	dir := t.TempDir()
	weftDir := filepath.Join(dir, ".weft")
	if err := os.MkdirAll(weftDir, 0o755); err != nil {
		t.Fatal(err)
	}
	yamlContent := `max_concurrent: 2
session_timeout: 5m
executors:
  - name: claude
    adapter: claude
    max_concurrent: 1
`
	if err := os.WriteFile(filepath.Join(weftDir, "daemon.yaml"), []byte(yamlContent), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg, err := LoadConfig(dir)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if cfg.ExecutionTimeout != 30*time.Minute {
		t.Errorf("ExecutionTimeout with absent key: got %v, want 30m", cfg.ExecutionTimeout)
	}
}

// An explicit execution_timeout is honoured, and is INDEPENDENT of
// session_timeout — the two are different limits at different layers.
func TestDaemonConfig_LoadConfig_ExecutionTimeoutIsIndependentOfSessionTimeout(t *testing.T) {
	dir := t.TempDir()
	weftDir := filepath.Join(dir, ".weft")
	if err := os.MkdirAll(weftDir, 0o755); err != nil {
		t.Fatal(err)
	}
	yamlContent := `max_concurrent: 2
session_timeout: 5m
execution_timeout: 90s
executors:
  - name: claude
    adapter: claude
    max_concurrent: 1
`
	if err := os.WriteFile(filepath.Join(weftDir, "daemon.yaml"), []byte(yamlContent), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg, err := LoadConfig(dir)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if cfg.ExecutionTimeout != 90*time.Second {
		t.Errorf("ExecutionTimeout from YAML: got %v, want 90s", cfg.ExecutionTimeout)
	}
	if cfg.SessionTimeout != 5*time.Minute {
		t.Errorf("SessionTimeout from YAML: got %v, want 5m", cfg.SessionTimeout)
	}
}

func TestDaemonConfig_Validate_ExecutionTimeoutZero(t *testing.T) {
	cfg := DefaultConfig()
	cfg.ExecutionTimeout = 0

	err := cfg.Validate()
	if err == nil {
		t.Fatal("expected error for execution_timeout=0")
	}
	if !strings.Contains(err.Error(), "execution_timeout") {
		t.Errorf("Validate error = %v, want it to name execution_timeout", err)
	}
}

func TestDaemonConfig_Validate_DrainTimeoutZero(t *testing.T) {
	cfg := DefaultConfig()
	cfg.DrainTimeout = 0

	err := cfg.Validate()
	if err == nil {
		t.Fatal("expected error for drain_timeout=0")
	}
}

func TestDaemonConfig_Validate_ExecutorConcurrencyExceedsGlobal(t *testing.T) {
	cfg := DefaultConfig()
	cfg.MaxConcurrent = 2
	cfg.Executors = []ExecutorDefinition{
		{Name: "claude", Adapter: "claude", MaxConcurrent: 3},
	}

	err := cfg.Validate()
	if err == nil {
		t.Fatal("expected error when executor max_concurrent exceeds global")
	}
	if !strings.Contains(err.Error(), "exceeds global") {
		t.Errorf("error should mention exceeds global: %v", err)
	}
}

func TestDaemonConfig_WorkspacePolicy_DefaultIsShared(t *testing.T) {
	cfg := DefaultConfig()
	if cfg.WorkspacePolicy != WorkspacePolicyShared {
		t.Errorf("default WorkspacePolicy: got %q, want %q", cfg.WorkspacePolicy, WorkspacePolicyShared)
	}
}

func TestDaemonConfig_WorkspacePolicy_ParsesFromYAML(t *testing.T) {
	dir := t.TempDir()
	weftDir := filepath.Join(dir, ".weft")
	if err := os.MkdirAll(weftDir, 0o755); err != nil {
		t.Fatal(err)
	}

	yamlContent := `max_concurrent: 1
workspace_policy: dedicated
executors:
  - name: claude
    adapter: claude
    max_concurrent: 1
`
	if err := os.WriteFile(filepath.Join(weftDir, "daemon.yaml"), []byte(yamlContent), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg, err := LoadConfig(dir)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if cfg.WorkspacePolicy != WorkspacePolicyDedicated {
		t.Errorf("WorkspacePolicy: got %q, want %q", cfg.WorkspacePolicy, WorkspacePolicyDedicated)
	}
}

func TestDaemonConfig_WorkspacePolicy_WorktreeValid(t *testing.T) {
	cfg := DefaultConfig()
	cfg.WorkspacePolicy = WorkspacePolicyWorktree
	if err := cfg.Validate(); err != nil {
		t.Errorf("worktree policy should be valid: %v", err)
	}
}

func TestDaemonConfig_WorkspacePolicy_DedicatedRequiresMaxConcurrent1(t *testing.T) {
	cfg := DefaultConfig()
	cfg.WorkspacePolicy = WorkspacePolicyDedicated
	// Default MaxConcurrent is 3, should fail
	err := cfg.Validate()
	if err == nil {
		t.Fatal("expected error for dedicated policy with max_concurrent > 1")
	}
	if !strings.Contains(err.Error(), "dedicated") {
		t.Errorf("error should mention dedicated: %v", err)
	}
	if !strings.Contains(err.Error(), "max_concurrent") {
		t.Errorf("error should mention max_concurrent: %v", err)
	}
}

func TestDaemonConfig_WorkspacePolicy_DedicatedWithMaxConcurrent1Valid(t *testing.T) {
	cfg := DefaultConfig()
	cfg.WorkspacePolicy = WorkspacePolicyDedicated
	cfg.MaxConcurrent = 1
	cfg.Executors = []ExecutorDefinition{
		{Name: "claude", Adapter: "claude", MaxConcurrent: 1},
	}
	if err := cfg.Validate(); err != nil {
		t.Errorf("dedicated policy with max_concurrent=1 should be valid: %v", err)
	}
}

func TestDaemonConfig_WorkspacePolicy_EmptyDefaultsToShared(t *testing.T) {
	dir := t.TempDir()
	weftDir := filepath.Join(dir, ".weft")
	if err := os.MkdirAll(weftDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// YAML with no workspace_policy
	yamlContent := `max_concurrent: 2
executors:
  - name: claude
    adapter: claude
    max_concurrent: 1
`
	if err := os.WriteFile(filepath.Join(weftDir, "daemon.yaml"), []byte(yamlContent), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg, err := LoadConfig(dir)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if cfg.WorkspacePolicy != WorkspacePolicyShared {
		t.Errorf("WorkspacePolicy: got %q, want %q (default)", cfg.WorkspacePolicy, WorkspacePolicyShared)
	}
}

func TestDaemonConfig_GenerateDefault(t *testing.T) {
	dir := t.TempDir()
	weftDir := filepath.Join(dir, ".weft")

	err := GenerateDefault(dir)
	if err != nil {
		t.Fatalf("GenerateDefault: %v", err)
	}

	// File should exist
	path := filepath.Join(weftDir, "daemon.yaml")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading generated file: %v", err)
	}

	content := string(data)

	// Should contain comments (lines starting with #)
	hasComments := false
	for _, line := range strings.Split(content, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			hasComments = true
			break
		}
	}
	if !hasComments {
		t.Error("generated config should contain comments")
	}

	// Should contain key fields
	for _, key := range []string{"max_concurrent", "dispatch_interval", "session_timeout", "drain_timeout", "executors"} {
		if !strings.Contains(content, key) {
			t.Errorf("generated config missing key %q", key)
		}
	}

	// Should be loadable
	cfg, err := LoadConfig(dir)
	if err != nil {
		t.Fatalf("loading generated config: %v", err)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("generated config should be valid: %v", err)
	}
}

func TestDaemonConfig_GenerateDefault_ReturnsCloseError(t *testing.T) {
	orig := openDaemonConfigFile
	openDaemonConfigFile = func(path string, flag int, perm os.FileMode) (daemonConfigWriter, error) {
		f, err := os.OpenFile(path, flag, perm)
		if err != nil {
			return nil, err
		}
		return failingCloseDaemonConfigFile{f}, nil
	}
	t.Cleanup(func() { openDaemonConfigFile = orig })

	err := GenerateDefault(t.TempDir())
	if err == nil {
		t.Fatal("expected error from failing Close")
	}
	if !strings.Contains(err.Error(), "closing default daemon config") {
		t.Errorf("error should mention closing default daemon config, got: %v", err)
	}
}

// failingCloseDaemonConfigFile wraps a real config file so writes succeed but
// Close reports an error.
type failingCloseDaemonConfigFile struct {
	*os.File
}

func (f failingCloseDaemonConfigFile) Close() error {
	if err := f.File.Close(); err != nil {
		return err
	}
	return errors.New("injected close failure")
}

func TestDaemonConfig_GenerateDefault_NoOverwrite(t *testing.T) {
	dir := t.TempDir()
	weftDir := filepath.Join(dir, ".weft")
	if err := os.MkdirAll(weftDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Write a pre-existing file
	path := filepath.Join(weftDir, "daemon.yaml")
	if err := os.WriteFile(path, []byte("existing"), 0o644); err != nil {
		t.Fatal(err)
	}

	err := GenerateDefault(dir)
	if err == nil {
		t.Fatal("expected error when file already exists")
	}
	if !strings.Contains(err.Error(), "already exists") {
		t.Errorf("error should mention already exists: %v", err)
	}

	// Original file should be untouched
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "existing" {
		t.Error("existing file was overwritten")
	}
}

func TestDaemonConfig_LoadConfig_InvalidYAML(t *testing.T) {
	dir := t.TempDir()
	weftDir := filepath.Join(dir, ".weft")
	if err := os.MkdirAll(weftDir, 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(weftDir, "daemon.yaml"), []byte(":::invalid"), 0o644); err != nil {
		t.Fatal(err)
	}

	_, err := LoadConfig(dir)
	if err == nil {
		t.Fatal("expected error for invalid YAML")
	}
}

func TestDaemonConfig_PartialYAML_DefaultsFilled(t *testing.T) {
	dir := t.TempDir()
	weftDir := filepath.Join(dir, ".weft")
	if err := os.MkdirAll(weftDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Only override max_concurrent, everything else should get defaults
	yamlContent := `max_concurrent: 10
executors:
  - name: my-claude
    adapter: claude
    max_concurrent: 5
`
	if err := os.WriteFile(filepath.Join(weftDir, "daemon.yaml"), []byte(yamlContent), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg, err := LoadConfig(dir)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}

	if cfg.MaxConcurrent != 10 {
		t.Errorf("MaxConcurrent: got %d, want 10", cfg.MaxConcurrent)
	}
	// Unset durations should get defaults
	if cfg.DispatchInterval != 10*time.Second {
		t.Errorf("DispatchInterval: got %v, want 10s (default)", cfg.DispatchInterval)
	}
	if cfg.SessionTimeout != 30*time.Minute {
		t.Errorf("SessionTimeout: got %v, want 30m (default)", cfg.SessionTimeout)
	}
	if cfg.DrainTimeout != 60*time.Second {
		t.Errorf("DrainTimeout: got %v, want 60s (default)", cfg.DrainTimeout)
	}
	if !cfg.Notifications.Desktop {
		t.Error("notifications.desktop: got false, want default true")
	}
}

func TestDaemonConfigValidateAdapterMembership(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	for _, tc := range []struct {
		name, adapter string
		refuse        bool
	}{
		{"custom-name", "claude", false},
		{"missing-binary", "codex", false},
		{"custom-backend", "unregistered-fixture", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := DefaultConfig()
			cfg.Executors = append(cfg.Executors, ExecutorDefinition{Name: tc.name, Adapter: tc.adapter, MaxConcurrent: 1})
			err := cfg.Validate()
			if tc.refuse {
				if err == nil || !strings.Contains(err.Error(), tc.adapter) || !strings.Contains(err.Error(), tc.name) || !strings.Contains(err.Error(), "is not registered") {
					t.Fatalf("config accepted unregistered adapter: %v", err)
				}
			} else if err != nil {
				t.Fatalf("registered adapter with custom executor name was refused: %v", err)
			}
		})
	}
}
