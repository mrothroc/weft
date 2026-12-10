package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInstallDryRunPlansGeminiOpenStandardSkills(t *testing.T) {
	tmp := t.TempDir()
	_ = os.MkdirAll(filepath.Join(tmp, ".git"), 0o755)
	prevWd, _ := os.Getwd()
	_ = os.Chdir(tmp)
	t.Cleanup(func() { _ = os.Chdir(prevWd) })

	buf, _, cleanup := withInstallTestEnv(t)
	t.Cleanup(cleanup)

	if err := execCmd(t, "install", "--client", "gemini", "--scope", "project", "--dry-run"); err != nil {
		t.Fatalf("dry-run: %v", err)
	}
	out := buf.String()
	if !strings.Contains(out, "skipped gemini: no MCP config surface; syncing managed assets only") {
		t.Errorf("expected MCP skip notice for asset-only gemini adapter, got:\n%s", out)
	}
	if !strings.Contains(out, filepath.Join(".gemini", "skills", "coordinator-task-discipline", "SKILL.md")) {
		t.Errorf("expected gemini dry-run to plan Agent Skills directory layout, got:\n%s", out)
	}
	if strings.Contains(out, filepath.Join(".gemini", "skills", "coordinator-task-discipline.md")) {
		t.Errorf("gemini dry-run planned legacy flat skill path:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(tmp, ".gemini", "skills")); !os.IsNotExist(err) {
		t.Errorf("dry-run wrote gemini skills dir: %v", err)
	}
}
