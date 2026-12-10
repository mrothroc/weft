package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestInstallProjectScopePrintsGitignoreBlock pins the version-control hint a
// project-scope install prints: a copyable .gitignore block naming the
// machine-local files it wrote, relative to the project root, and it never
// writes or rewrites the project's .gitignore.
func TestInstallProjectScopePrintsGitignoreBlock(t *testing.T) {
	tmp := t.TempDir()
	if err := os.MkdirAll(filepath.Join(tmp, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	existing := []byte("node_modules/\n")
	if err := os.WriteFile(filepath.Join(tmp, ".gitignore"), existing, 0o644); err != nil {
		t.Fatal(err)
	}
	chdirForTest(t, tmp)
	buf, _, cleanup := withInstallTestEnv(t)
	t.Cleanup(cleanup)

	if err := execCmd(t, "install", "--client", "claude-code", "--scope", "project"); err != nil {
		t.Fatalf("execute: %v", err)
	}
	out := buf.String()
	marker := "Keep these machine-local files out of Git; add them to .gitignore:"
	i := strings.Index(out, marker)
	if i < 0 {
		t.Fatalf("install output has no .gitignore block:\n%s", out)
	}
	block := out[i:]
	for _, want := range []string{"\n.mcp.json\n", "\n.claude/.weft-managed-index.json\n", "\n.claude/commands/plan.md\n", "\n.claude/skills/first-use/\n"} {
		if !strings.Contains(block, want) {
			t.Errorf("block missing %q:\n%s", strings.TrimSpace(want), block)
		}
	}
	if strings.Contains(block, tmp) {
		t.Errorf("block must use project-relative paths:\n%s", block)
	}
	got, err := os.ReadFile(filepath.Join(tmp, ".gitignore"))
	if err != nil || string(got) != string(existing) {
		t.Fatalf("install changed .gitignore: %q, %v", got, err)
	}
}

// TestInstallUserScopePrintsNoGitignoreBlock keeps user-scope installs quiet:
// nothing they write lives in the repository.
func TestInstallUserScopePrintsNoGitignoreBlock(t *testing.T) {
	tmp := t.TempDir()
	if err := os.MkdirAll(filepath.Join(tmp, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	chdirForTest(t, tmp)
	buf, _, cleanup := withInstallTestEnv(t)
	t.Cleanup(cleanup)
	if err := execCmd(t, "install", "--client", "claude-code"); err != nil {
		t.Fatalf("execute: %v", err)
	}
	if strings.Contains(buf.String(), ".gitignore") {
		t.Fatalf("user-scope install printed a .gitignore block:\n%s", buf.String())
	}
}
