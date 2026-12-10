package execproc

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func TestWriteExecutableInCreatesAndTruncates(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()

	if err := WriteExecutableIn(root, "tool", []byte("first, longer body"), 0700); err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := WriteExecutableIn(root, "tool", []byte("second"), 0600); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "tool"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "second" {
		t.Fatalf("content = %q, want the second write only", got)
	}
	info, err := os.Stat(filepath.Join(dir, "tool"))
	if err != nil {
		t.Fatal(err)
	}
	// Permissions come from creation; rewriting an existing file keeps them.
	if mode := info.Mode().Perm(); mode&0100 == 0 {
		t.Fatalf("mode = %v, want the creating write's executable bit kept", mode)
	}
}

func TestWriteExecutableInRefusesDanglingSymlink(t *testing.T) {
	dir := t.TempDir()
	if err := os.Symlink("missing", filepath.Join(dir, "tool")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()

	err = WriteExecutableIn(root, "tool", []byte("body"), 0700)
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("err = %v, want not-exist rather than creating through the link", err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "missing")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("link target was created: %v", err)
	}
}
