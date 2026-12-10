package runtimeenv

import (
	"path/filepath"
	"testing"

	"wefthq.dev/weft/internal/worker/runtimepath"
)

// SetRuntimeRoot selects a fresh explicit runtime for a test without changing
// HOME. The runtime owner creates and validates its private directory chain.
func SetRuntimeRoot(t testing.TB) string {
	t.Helper()
	root := NewRuntimeRoot(t)
	t.Setenv(runtimepath.Env, root)
	return root
}

// NewRuntimeRoot creates a private runtime without changing process environment.
// Subprocess fixtures can use it from parallel tests.
func NewRuntimeRoot(t testing.TB) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "runtime")
	if err := runtimepath.EnsurePrivateDirectory(root); err != nil {
		t.Fatal(err)
	}
	physical, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	return physical
}
