package plugin

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAtomicReplaceDir_RestoresOnRenameFailure(t *testing.T) {
	parent := t.TempDir()
	dest := filepath.Join(parent, "plugin")
	if err := os.MkdirAll(dest, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dest, "marker"), []byte("original"), 0o644); err != nil {
		t.Fatal(err)
	}
	staging := filepath.Join(parent, ".staging")
	if err := os.MkdirAll(staging, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staging, "marker"), []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}

	originalRenameDir := renameDir
	renameDir = func(_, _ string) error {
		return fmt.Errorf("injected rename failure")
	}
	defer func() { renameDir = originalRenameDir }()

	if err := AtomicReplaceDir(staging, dest); err == nil {
		t.Fatal("AtomicReplaceDir succeeded, want injected rename failure")
	}
	data, err := os.ReadFile(filepath.Join(dest, "marker"))
	if err != nil {
		t.Fatalf("reading restored marker: %v", err)
	}
	if got := string(data); got != "original" {
		t.Fatalf("restored marker = %q, want %q", got, "original")
	}
	assertNoAtomicReplaceBackup(t, parent)
}

func TestAtomicReplaceDir_ReplacesExisting(t *testing.T) {
	parent := t.TempDir()
	dest := filepath.Join(parent, "plugin")
	if err := os.MkdirAll(dest, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dest, "marker"), []byte("original"), 0o644); err != nil {
		t.Fatal(err)
	}
	staging := filepath.Join(parent, ".staging")
	if err := os.MkdirAll(staging, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staging, "marker"), []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := AtomicReplaceDir(staging, dest); err != nil {
		t.Fatalf("AtomicReplaceDir: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(dest, "marker"))
	if err != nil {
		t.Fatalf("reading replacement marker: %v", err)
	}
	if got := string(data); got != "new" {
		t.Fatalf("replacement marker = %q, want %q", got, "new")
	}
	if _, err := os.Stat(staging); !os.IsNotExist(err) {
		t.Fatalf("staging directory still exists, stat err: %v", err)
	}
	assertNoAtomicReplaceBackup(t, parent)
}

func assertNoAtomicReplaceBackup(t *testing.T, parent string) {
	t.Helper()
	entries, err := os.ReadDir(parent)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.Contains(entry.Name(), ".old") {
			t.Fatalf("leftover backup entry %q", entry.Name())
		}
	}
}
