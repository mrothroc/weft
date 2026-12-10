package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/internal/executor"
)

// writeExecutableFixture writes an executable file and returns its absolute
// path. add-executor validates that --binary is an executable regular file.
func writeExecutableFixture(t *testing.T, dir, name string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestAddExecutor_RegistersAdapterUnderAnotherBinaryName is the AC1/AC2 test:
// on a host where the pi adapter's binary is /usr/local/bin/pig, add-executor
// offers only the name "pi" and requires it detected on PATH. The operator
// names the executor and the binary explicitly and gets an explicit executors
// entry carrying name, adapter and binary_path.
func TestAddExecutor_RegistersAdapterUnderAnotherBinaryName(t *testing.T) {
	dir := t.TempDir()
	binary := writeExecutableFixture(t, dir, "pig")
	chdirForTest(t, dir)

	cmd := newAddExecutorCommand()
	buf := new(strings.Builder)
	cmd.SetOut(buf)
	cmd.SetArgs([]string{"pig", "--adapter", "pi", "--binary", binary})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("add-executor pig --adapter pi --binary %s: %v", binary, err)
	}

	cfg, err := daemon.LoadConfig(dir)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	var got *daemon.ExecutorDefinition
	for i := range cfg.Executors {
		if cfg.Executors[i].Name == "pig" {
			got = &cfg.Executors[i]
			break
		}
	}
	if got == nil {
		t.Fatalf("executor pig not written; executors=%+v", cfg.Executors)
	}
	if got.Adapter != "pi" {
		t.Errorf("adapter = %q, want pi", got.Adapter)
	}
	if got.BinaryPath != binary {
		t.Errorf("binary_path = %q, want %q", got.BinaryPath, binary)
	}
	if got.MaxConcurrent != 1 {
		t.Errorf("max_concurrent = %d, want 1", got.MaxConcurrent)
	}
	if !strings.Contains(buf.String(), "binary_path: "+binary) {
		t.Errorf("confirmation does not name the recorded binary:\n%s", buf.String())
	}
}

// TestAddExecutor_WritesExplicitDefinitionWhenOnlyPresetEnabled is the
// preset-vs-explicit regression at the CLI seam: daemon.yaml that merely
// enables the codex preset must still accept an explicit codex definition with
// its own binary, and report the write truthfully.
func TestAddExecutor_WritesExplicitDefinitionWhenOnlyPresetEnabled(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".weft"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".weft", "daemon.yaml"), []byte("enabled_executors: [codex]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	binary := writeExecutableFixture(t, dir, "codex")
	chdirForTest(t, dir)

	cmd := newAddExecutorCommand()
	buf := new(strings.Builder)
	cmd.SetOut(buf)
	cmd.SetArgs([]string{"codex", "--adapter", "codex", "--binary", binary})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("add-executor codex --adapter codex --binary %s: %v", binary, err)
	}
	if !strings.Contains(buf.String(), "binary_path: "+binary) {
		t.Errorf("confirmation does not name the recorded binary:\n%s", buf.String())
	}

	cfg, err := daemon.LoadConfig(dir)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	var got *daemon.ExecutorDefinition
	for i := range cfg.Executors {
		if cfg.Executors[i].Name == "codex" {
			got = &cfg.Executors[i]
			break
		}
	}
	if got == nil {
		t.Fatalf("codex not written; executors=%+v", cfg.Executors)
	}
	if got.BinaryPath != binary {
		t.Errorf("binary_path = %q, want %q", got.BinaryPath, binary)
	}
}

func TestAddExecutorRefusesInvalidExistingEnvAllowlist(t *testing.T) {
	dir := t.TempDir()
	chdirForTest(t, dir)
	path := filepath.Join(dir, ".weft", "daemon.yaml")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	original := "executors: [{name: pi, adapter: pi, max_concurrent: 1, env_allowlist: [WEFT_TASK_TOKEN]}]\n"
	if err := os.WriteFile(path, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	binary := writeExecutableFixture(t, dir, "pig")
	cmd := newAddExecutorCommand()
	cmd.SetArgs([]string{"pig", "--adapter", "pi", "--binary", binary})
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "env_allowlist") {
		t.Errorf("add-executor accepted an invalid existing profile: %v", err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != original {
		t.Error("invalid catalogue was changed")
	}
}

// TestAddExecutor_RefusesNonExecutableBinary is the AC2 refusal: a path that
// exists but carries no executable bit must be refused before any bytes are
// written.
func TestAddExecutor_RefusesNonExecutableBinary(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "pig")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\nexit 0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	chdirForTest(t, dir)

	cmd := newAddExecutorCommand()
	cmd.SetOut(new(strings.Builder))
	cmd.SetArgs([]string{"pig", "--adapter", "pi", "--binary", binary})
	err := cmd.Execute()
	if err == nil {
		t.Fatal("add-executor accepted a non-executable --binary")
	}
	if !strings.Contains(err.Error(), "executable") {
		t.Fatalf("refusal %q does not explain the executable requirement", err)
	}
	if _, statErr := os.Stat(filepath.Join(dir, ".weft", "daemon.yaml")); !os.IsNotExist(statErr) {
		t.Fatalf("refusal wrote daemon.yaml: %v", statErr)
	}
}

// TestAddExecutor_RefusesUnknownAdapter pins the adapter refusal: a name that
// is not a registered adapter is rejected and the supported adapters are named.
func TestAddExecutor_RefusesUnknownAdapter(t *testing.T) {
	dir := t.TempDir()
	binary := writeExecutableFixture(t, dir, "pig")
	chdirForTest(t, dir)

	cmd := newAddExecutorCommand()
	cmd.SetOut(new(strings.Builder))
	cmd.SetArgs([]string{"pig", "--adapter", "not-an-adapter", "--binary", binary})
	err := cmd.Execute()
	if err == nil {
		t.Fatal("add-executor accepted an unregistered adapter")
	}
	if !strings.Contains(err.Error(), executor.SupportedAdaptersHint()) {
		t.Fatalf("refusal %q does not list the supported adapters", err)
	}
}

// TestAddExecutor_ExplicitFlagsAreDocumented pins AC2's "flags shown in --help":
// the adapter and binary flags exist on the command and appear in its help.
func TestAddExecutor_ExplicitFlagsAreDocumented(t *testing.T) {
	cmd := newAddExecutorCommand()
	for _, flag := range []string{"adapter", "binary"} {
		if cmd.Flags().Lookup(flag) == nil {
			t.Fatalf("add-executor has no --%s flag", flag)
		}
	}

	out := new(strings.Builder)
	cmd.SetOut(out)
	cmd.SetErr(out)
	cmd.SetArgs([]string{"--help"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("add-executor --help: %v", err)
	}
	for _, flag := range []string{"--adapter", "--binary"} {
		if !strings.Contains(out.String(), flag) {
			t.Errorf("add-executor --help does not show %s:\n%s", flag, out.String())
		}
	}
}
