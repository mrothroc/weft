package releasecode

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBlobNestedFileAndDirectory(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	run := func(args ...string) {
		t.Helper()
		if _, err := Git(ctx, root, 4096, args...); err != nil {
			t.Fatal(err)
		}
	}
	run("init", "-b", "main")
	run("config", "commit.gpgsign", "false")
	run("config", "user.name", "Fixture")
	run("config", "user.email", "fixture@example.invalid")
	dir := filepath.Join(root, "outer", "inner")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	want := []byte("nested committed bytes\n")
	if err := os.WriteFile(filepath.Join(dir, "file.txt"), want, 0600); err != nil {
		t.Fatal(err)
	}
	run("add", ".")
	run("commit", "-m", "nested fixture")
	head, err := Head(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	got, err := Blob(ctx, root, head, "outer/inner/file.txt")
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("nested blob bytes: got=%q err=%v want=%q", got, err, want)
	}
	if _, err := Blob(ctx, root, head, "outer/inner"); err == nil || !strings.Contains(err.Error(), "not a regular tracked commit blob") {
		t.Fatalf("directory must refuse as a tree: %v", err)
	}
}

func TestGitRejectsEmptyArguments(t *testing.T) {
	if _, err := Git(context.Background(), t.TempDir(), 4096); err == nil || err.Error() != "git command requires arguments" {
		t.Fatalf("empty arguments must return an error without panicking: %v", err)
	}
}

func TestBlobRejectsBlankPathBeforeGit(t *testing.T) {
	// An unusable executable path ensures rejection happens before invoking Git.
	t.Setenv("PATH", t.TempDir())
	for _, path := range []string{"", " ", "\t\n"} {
		if _, err := Blob(context.Background(), t.TempDir(), strings.Repeat("a", 40), path); err == nil || err.Error() != "invalid commit blob path" {
			t.Fatalf("blank path %q must be refused before Git: %v", path, err)
		}
	}
}
