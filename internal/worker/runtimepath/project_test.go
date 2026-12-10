package runtimepath

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func projectGit(t *testing.T, source string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", source}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestRuntimeResolveForProject(t *testing.T) {
	home, source := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("WEFT_RUNTIME_DIR", "")
	projectGit(t, source, "init", "-q")
	projectGit(t, source, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-qm", "initial")
	linked := filepath.Join(t.TempDir(), "linked")
	projectGit(t, source, "worktree", "add", "--detach", linked, "HEAD")
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(source, alias); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, project, root string
		refuse              bool
	}{
		{"checkout", source, filepath.Join(source, "missing", "pool"), true},
		{"common", linked, filepath.Join(source, ".git", "missing", "pool"), true},
		{"alias", alias, filepath.Join(alias, "missing", "pool"), true},
		{"outside", linked, filepath.Join(t.TempDir(), "pool"), false},
		{"non-git", t.TempDir(), filepath.Join(t.TempDir(), "pool"), false},
		{"default", source, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ResolveForProject(context.Background(), tc.root, home, tc.project)
			if (err != nil) != tc.refuse {
				t.Fatalf("refuse=%v err=%v", tc.refuse, err)
			}
			if tc.root != "" {
				if _, err := os.Lstat(tc.root); !os.IsNotExist(err) {
					t.Fatalf("resolver wrote root: %v", err)
				}
			}
		})
	}
}

func TestRuntimeResolveForProjectLocalizedNonGit(t *testing.T) {
	home, bin := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("LANG", "de_DE.UTF-8")
	t.Setenv("LC_ALL", "de_DE.UTF-8")
	// Deterministic locale-sensitive Git double: does not depend on installed
	// translations, and refuses a non-C command environment.
	script := "#!/bin/sh\nif [ \"$LC_ALL\" = C ] && [ \"$LANG\" = C ]; then echo 'fatal: not a git repository (or any of the parent directories): .git' >&2; else echo 'fatal: kein Git-Repository' >&2; fi\nexit 128\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	if _, err := ResolveForProject(t.Context(), filepath.Join(t.TempDir(), "pool"), home, t.TempDir()); err != nil {
		t.Fatalf("localized non-Git cwd refused: %v", err)
	}
	// With no override even a missing Git executable is irrelevant.
	t.Setenv("PATH", t.TempDir())
	if _, err := ResolveForProject(t.Context(), "", home, t.TempDir()); err != nil {
		t.Fatalf("default added Git dependency: %v", err)
	}
}
