package cliartifact

import (
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Membership fixtures never use the operator's config, index or HOME.
func TestHermeticSourceMembership(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	git, err = filepath.Abs(git)
	if err != nil {
		t.Fatal(err)
	}
	fixture := func(t *testing.T) (string, []string) {
		t.Helper()
		root, home := t.TempDir(), t.TempDir()
		env := []string{"HOME=" + home, "PATH=" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull}
		cmd := exec.Command(git, "init", "-q", root)
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("private git init: %v: %s", err, out)
		}
		return root, env
	}
	write := func(t *testing.T, dir, name, value string) {
		t.Helper()
		owner, err := os.OpenRoot(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = owner.Close() }()
		if err := owner.WriteFile(name, []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	want := fmt.Sprintf("%x", sha256.Sum256([]byte("visible.go\x00package fixture\n")))
	t.Run("global_excludes_do_not_hide_source", func(t *testing.T) {
		root, _ := fixture(t)
		write(t, root, "visible.go", "package fixture\n")
		home := t.TempDir()
		excludes := filepath.Join(home, "ignore")
		write(t, home, "ignore", "visible.go\n")
		write(t, home, "config", "[core]\n excludesFile = "+excludes+"\n")
		t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(home, "config"))
		t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
		got, err := sourceDigest(root)
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Fatalf("hermetic_source_refused: global excludes hid source: got %s want %s", got, want)
		}
	})
	t.Run("ambient_git_directory_ignored", func(t *testing.T) {
		root, _ := fixture(t)
		foreign, _ := fixture(t)
		write(t, root, "visible.go", "package fixture\n")
		t.Setenv("GIT_DIR", filepath.Join(foreign, ".git"))
		t.Setenv("GIT_WORK_TREE", foreign)
		got, err := sourceDigest(root)
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Fatalf("hermetic_source_refused: inherited Git directory changed membership: %s", got)
		}
	})
	t.Run("local_ignore_remains_authoritative", func(t *testing.T) {
		root, _ := fixture(t)
		write(t, root, "visible.go", "package fixture\n")
		write(t, root, ".gitignore", "visible.go\n")
		got, err := sourceDigest(root)
		if err != nil {
			t.Fatal(err)
		}
		empty := fmt.Sprintf("%x", sha256.Sum256(nil))
		if !strings.EqualFold(got, empty) {
			t.Fatalf("hermetic_source_refused: local ignore lost: %s", got)
		}
	})
}
