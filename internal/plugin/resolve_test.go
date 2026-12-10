package plugin

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestResolveBinary_OnPath(t *testing.T) {
	// "go" should be on PATH in any Go development environment.
	path, err := ResolveBinary("go", "/tmp")
	if err != nil {
		t.Fatalf("ResolveBinary(go): %v", err)
	}
	if path == "" {
		t.Error("expected non-empty path for 'go' binary")
	}
}

func TestResolveBinary_RelativeToManifest(t *testing.T) {
	dir := t.TempDir()
	binPath := filepath.Join(dir, "my-plugin")
	if err := os.WriteFile(binPath, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	path, err := ResolveBinary("./my-plugin", dir)
	if err != nil {
		t.Fatalf("ResolveBinary(./my-plugin): %v", err)
	}
	if path != binPath {
		t.Errorf("got %q, want %q", path, binPath)
	}
}

func TestResolveBinary_AbsolutePath(t *testing.T) {
	dir := t.TempDir()
	binPath := filepath.Join(dir, "abs-plugin")
	if err := os.WriteFile(binPath, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	path, err := ResolveBinary(binPath, "/other")
	if err != nil {
		t.Fatalf("ResolveBinary(%s): %v", binPath, err)
	}
	if path != binPath {
		t.Errorf("got %q, want %q", path, binPath)
	}
}

func TestResolveBinary_NotFound(t *testing.T) {
	_, err := ResolveBinary("nonexistent-binary-xyz-12345", "/tmp")
	if err == nil {
		t.Fatal("expected error for nonexistent binary")
	}
	if !strings.Contains(err.Error(), "not found") {
		t.Errorf("error should mention 'not found', got: %v", err)
	}
}

func TestResolveBinary_RelativeNotFound(t *testing.T) {
	_, err := ResolveBinary("./missing-plugin", "/tmp/nonexistent-dir")
	if err == nil {
		t.Fatal("expected error for missing relative binary")
	}
	if !strings.Contains(err.Error(), "not found") {
		t.Errorf("error should mention 'not found', got: %v", err)
	}
}

func TestResolveBinary_Empty(t *testing.T) {
	_, err := ResolveBinary("", "/tmp")
	if err == nil {
		t.Fatal("expected error for empty binary")
	}
}
