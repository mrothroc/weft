package runtimeregistry

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestRegistryRuntimeOverride(t *testing.T) {
	home := t.TempDir()
	root := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WEFT_RUNTIME_DIR", root)
	physical, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	reg, err := NewWithInputs(runtimepath.Capture())
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(physical, "workers")
	if reg.BaseDir() != want {
		t.Fatalf("registry = %q, want override %q", reg.BaseDir(), want)
	}
	if _, err := os.Stat(want); !os.IsNotExist(err) {
		t.Fatalf("constructor wrote registry: %v", err)
	}
	if err := reg.Write(sampleEntry()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(want, sampleEntry().WorkerID+".json")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(home, ".weft")); !os.IsNotExist(err) {
		t.Fatalf("HOME polluted: %v", err)
	}
}

func TestRegistryRejectsChildAliasBeforeWrite(t *testing.T) {
	home, root, target := t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WEFT_RUNTIME_DIR", root)
	if err := os.Symlink(target, filepath.Join(root, "workers")); err != nil {
		t.Fatal(err)
	}
	if _, err := NewWithInputs(runtimepath.Capture()); err == nil {
		t.Fatal("symlinked workers child accepted")
	}
	entries, err := os.ReadDir(target)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatal("alias target modified")
	}
}

func TestRegistryRevalidatesBeforeWrite(t *testing.T) {
	home, root, target := t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WEFT_RUNTIME_DIR", root)
	reg, err := NewWithInputs(runtimepath.Capture())
	if err != nil {
		t.Fatal(err)
	}
	// Change the selected directory after construction, before any write.
	if err := os.Symlink(target, reg.BaseDir()); err != nil {
		if err := os.MkdirAll(root, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, reg.BaseDir()); err != nil {
			t.Fatal(err)
		}
	}
	if err := reg.Write(sampleEntry()); err == nil {
		t.Fatal("late alias accepted by writer")
	}
	entries, err := os.ReadDir(target)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatal("writer modified alias target")
	}
}

func TestRegistryRuntimeOverrideExisting0755Consumer(t *testing.T) {
	root, home := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("WEFT_RUNTIME_DIR", root)
	if err := os.Chmod(root, 0755); err != nil {
		t.Fatal(err)
	}
	_, err := NewWithInputs(runtimepath.Capture())
	if err == nil {
		t.Fatal("existing 0755 root accepted")
	}
	for _, want := range []string{root, "mode 0755", "must be 0700", "chmod 0700 " + root} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("refusal missing %q: %v", want, err)
		}
	}
	info, err := os.Stat(root)
	if err != nil || info.Mode().Perm() != 0755 {
		t.Fatalf("root permissions changed: %v %v", info, err)
	}
	if _, err := os.Stat(filepath.Join(home, ".weft")); !os.IsNotExist(err) {
		t.Fatalf("HOME polluted: %v", err)
	}
}
