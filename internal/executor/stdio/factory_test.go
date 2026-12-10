package stdio

import (
	"testing"

	"wefthq.dev/weft/internal/executor"
)

// TestNewFactory_UsesBinaryPathAndArgs verifies the stdio factory spawns the
// executable named by BinaryPath (not Model) and threads Args through.
func TestNewFactory_UsesBinaryPathAndArgs(t *testing.T) {
	factory := NewFactory()
	exec, err := factory(executor.ExecutorConfig{
		Name:       "scripted",
		Adapter:    "stdio",
		BinaryPath: "/bin/echo",
		Args:       []string{"--flag", "value"},
		// Model carries an AI model name and must NOT be used as the binary.
		Model: "opus",
	})
	if err != nil {
		t.Fatalf("factory returned error: %v", err)
	}
	se, ok := exec.(*StdioExecutor)
	if !ok {
		t.Fatalf("expected *StdioExecutor, got %T", exec)
	}
	if se.binaryPath != "/bin/echo" {
		t.Errorf("binaryPath = %q, want /bin/echo (Model must not be used as the binary path)", se.binaryPath)
	}
	if len(se.args) != 2 || se.args[0] != "--flag" || se.args[1] != "value" {
		t.Errorf("args = %v, want [--flag value]", se.args)
	}
}

// TestNewFactory_ModelAsBinaryDeprecatedShim verifies the backward-compat
// fallback: when BinaryPath is empty, Model is treated as the binary path so
// existing configurations keep working during the deprecation window.
func TestNewFactory_ModelAsBinaryDeprecatedShim(t *testing.T) {
	factory := NewFactory()
	exec, err := factory(executor.ExecutorConfig{
		Name:    "legacy",
		Adapter: "stdio",
		Model:   "/bin/echo",
	})
	if err != nil {
		t.Fatalf("factory returned error: %v", err)
	}
	se := exec.(*StdioExecutor)
	if se.binaryPath != "/bin/echo" {
		t.Errorf("binaryPath = %q, want /bin/echo via deprecated shim", se.binaryPath)
	}
}

// TestNewFactory_RequiresBinaryPath verifies the factory errors when neither
// BinaryPath nor the deprecated Model fallback is set.
func TestNewFactory_RequiresBinaryPath(t *testing.T) {
	factory := NewFactory()
	if _, err := factory(executor.ExecutorConfig{Name: "empty", Adapter: "stdio"}); err == nil {
		t.Fatal("expected error when BinaryPath and Model are both empty")
	}
}
