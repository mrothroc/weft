package sourcefiles

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"wefthq.dev/weft/core/testutil/gitfixture"
)

func TestGoListsWorkingTreeSource(t *testing.T) {
	root := t.TempDir()
	gitfixture.Run(t, root, "init", "--template=", "-q")
	write := func(name, data string) {
		t.Helper()
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(".gitignore", "generated/\n")
	write(".git/info/exclude", "local.go\n")
	write("generated/ignored.go", "package p")
	write("generated/tracked.go", "package p")
	write("local.go", "package p")
	write("tracked.go", "package p")
	write("new file.go", "package p")
	write("deleted.go", "package p")
	write("notes.md", "notes")
	gitfixture.Run(t, root, "add", "-f", "--", "generated/tracked.go", "tracked.go", "deleted.go")
	if err := os.Remove(filepath.Join(root, "deleted.go")); err != nil {
		t.Fatal(err)
	}
	want := []string{"generated/tracked.go", "new file.go", "tracked.go"}
	if got := Go(t, root); !slices.Equal(got, want) {
		t.Fatalf("Go files = %q, want %q", got, want)
	}
}

func TestListGoRejectsEmptyAndFailedListings(t *testing.T) {
	root := t.TempDir()
	gitfixture.Run(t, root, "init", "--template=", "-q")
	if _, err := listGo(t, root); err == nil {
		t.Fatal("empty Git listing succeeded")
	}
	t.Setenv("PATH", t.TempDir())
	if _, err := listGo(t, root); err == nil {
		t.Fatal("Git listing succeeded without git on PATH")
	}
}
