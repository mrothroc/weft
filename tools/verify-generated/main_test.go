package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func fixture(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	write(t, root, "Makefile", "generate:\n\tcp source.txt artifact.txt\n")
	write(t, root, "source.txt", "canonical\n")
	write(t, root, "artifact.txt", "canonical\n")
	write(t, root, "other.txt", "unrelated\n")
	gitTest(t, root, "init", "--template=", "-q")
	gitTest(t, root, "config", "user.email", "fixture@example.invalid")
	gitTest(t, root, "config", "user.name", "fixture")
	gitTest(t, root, "add", ".")
	gitTest(t, root, "-c", "core.hooksPath=/dev/null", "commit", "-qm", "fixture")
	return root
}
func gitTest(t *testing.T, root string, args ...string) []byte {
	t.Helper()
	cmd := exec.Command("git", append([]string{"--no-optional-locks", "-C", root}, args...)...)
	cmd.Env = cleanEnv(os.Environ())
	b, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("fixture git %v: %v: %s", args, err, b)
	}
	return b
}
func cleanEnv(env []string) []string {
	var result []string
	for _, v := range env {
		if !strings.HasPrefix(v, "GIT_") {
			result = append(result, v)
		}
	}
	return append(result, "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
}
func write(t *testing.T, root, path, value string) {
	t.Helper()
	p := filepath.Join(root, path)
	if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(value), 0644); err != nil {
		t.Fatal(err)
	}
}
func read(t *testing.T, root, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, path))
	if err != nil {
		t.Fatal(err)
	}
	return b
}
func check(t *testing.T, root string, specs []string, opts options) (int, string) {
	t.Helper()
	var out bytes.Buffer
	rc := verify(context.Background(), root, specs, &out, opts)
	return rc, out.String()
}
func TestWorkingOnlyRefusal(t *testing.T) {
	root := fixture(t)
	write(t, root, "artifact.txt", "operator edit\n")
	before := read(t, root, "artifact.txt")
	rc, out := check(t, root, []string{"artifact.txt"}, options{})
	if rc != 1 || !strings.Contains(out, "WORKTREE_GENERATED_MISMATCH") {
		t.Fatalf("working-only mismatch was accepted: rc=%d output=%s", rc, out)
	}
	if strings.Contains(out, "COMMITTED_GENERATED_DRIFT") {
		t.Fatalf("working-only mismatch leaked into committed finding: %s", out)
	}
	if !bytes.Equal(before, read(t, root, "artifact.txt")) {
		t.Fatal("original working bytes were overwritten")
	}
}
func TestCleanPositiveControl(t *testing.T) {
	root := fixture(t)
	rc, out := check(t, root, []string{"artifact.txt"}, options{})
	if rc != 0 || !strings.Contains(out, "OK (1 selected pathspecs") {
		t.Fatalf("clean generated tree was refused: rc=%d output=%s", rc, out)
	}
}
func TestCommittedOnlyRefusal(t *testing.T) {
	root := fixture(t)
	write(t, root, "source.txt", "new source\n")
	write(t, root, "artifact.txt", "new source\n")
	rc, out := check(t, root, []string{"artifact.txt"}, options{})
	if rc != 1 || !strings.Contains(out, "COMMITTED_GENERATED_DRIFT") {
		t.Fatalf("committed generator drift was accepted: rc=%d output=%s", rc, out)
	}
	if strings.Contains(out, "WORKTREE_GENERATED_MISMATCH") {
		t.Fatalf("correct working output mislabeled: %s", out)
	}
}
func TestCurrentSourceInputs(t *testing.T) {
	for _, arm := range []string{"dirty", "untracked", "staged", "deleted"} {
		t.Run(arm, func(t *testing.T) {
			root := fixture(t)
			write(t, root, "source.txt", "current source\n")
			switch arm {
			case "untracked":
				write(t, root, "extra.txt", "extra\n")
				write(t, root, "Makefile", "generate:\n\tcat source.txt extra.txt > artifact.txt\n")
			case "staged":
				gitTest(t, root, "add", "source.txt")
			case "deleted":
				if err := os.Remove(filepath.Join(root, "other.txt")); err != nil {
					t.Fatal(err)
				}
				write(t, root, "Makefile", "generate:\n\ttest ! -e other.txt\n\tcp source.txt artifact.txt\n")
			}
			before := read(t, root, "artifact.txt")
			rc, out := check(t, root, []string{"artifact.txt"}, options{})
			if rc != 1 || !strings.Contains(out, "COMMITTED_GENERATED_DRIFT") {
				t.Fatalf("current source input was not generated: rc=%d output=%s", rc, out)
			}
			if !bytes.Equal(before, read(t, root, "artifact.txt")) {
				t.Fatal("original working bytes were overwritten")
			}
		})
	}
}
func TestGeneratedPresenceAndDiscovery(t *testing.T) {
	for _, arm := range []string{"missing", "new", "ignored", "empty", "mode"} {
		t.Run(arm, func(t *testing.T) {
			root := fixture(t)
			specs := []string{"artifact.txt", "outputs/*"}
			switch arm {
			case "missing":
				if err := os.Remove(filepath.Join(root, "artifact.txt")); err != nil {
					t.Fatal(err)
				}
			case "new", "ignored":
				write(t, root, "Makefile", "generate:\n\tcp source.txt artifact.txt\n\tmkdir -p outputs\n\tprintf new > outputs/new.txt\n")
				if arm == "ignored" {
					write(t, root, ".gitignore", "outputs/\n")
				}
			case "empty":
				write(t, root, "Makefile", "generate:\n\tcp source.txt artifact.txt\n\tmkdir -p outputs\n\t: > outputs/empty.txt\n")
			case "mode":
				write(t, root, "Makefile", "generate:\n\tcp source.txt artifact.txt\n\tchmod +x artifact.txt\n")
			}
			rc, out := check(t, root, specs, options{})
			if rc != 1 {
				t.Fatalf("selected generated output was omitted: rc=%d output=%s", rc, out)
			}
		})
	}
}
func TestOrderedSelftest(t *testing.T) {
	var out bytes.Buffer
	if err := selftest(&out); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out.String(), "selftest arm working-only\n") {
		t.Fatalf("isolating arm did not run first: %s", out.String())
	}
	if !strings.Contains(out.String(), "verify-generated-selftest: OK") {
		t.Fatalf("selftest did not finish: %s", out.String())
	}
}
