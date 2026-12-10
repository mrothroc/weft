package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/install"
)

// TestInstallSyncsManagedAssetsForClaudeCode is the integration test
// that exercises the acceptance criteria end-to-end:
// install a client and check that both the MCP entry AND the managed
// skills land on disk; re-run install and assert "no changes".
//
// We use --scope project from a temp dir so the test is fully
// sandboxed (no need to mock $HOME for the project paths). The
// embedded weft-platform and weft-sdlc plugins contribute skills —
// those plus the existing MCP write are the on-disk acceptance signal.
func TestInstallSyncsManagedAssetsForClaudeCode(t *testing.T) {
	tmp := t.TempDir()
	if err := os.MkdirAll(filepath.Join(tmp, ".git"), 0o755); err != nil {
		t.Fatalf("mkdir .git: %v", err)
	}
	prevWd, _ := os.Getwd()
	if err := os.Chdir(tmp); err != nil {
		t.Fatalf("chdir: %v", err)
	}
	t.Cleanup(func() { _ = os.Chdir(prevWd) })

	buf, _, cleanup := withInstallTestEnv(t)
	t.Cleanup(cleanup)

	if err := execCmd(t, "install", "--client", "claude-code", "--scope", "project"); err != nil {
		t.Fatalf("install: %v", err)
	}
	skillsDir := filepath.Join(tmp, ".claude", "skills")
	entries, err := os.ReadDir(skillsDir)
	if err != nil {
		t.Fatalf("read skills dir: %v", err)
	}
	if len(entries) == 0 {
		t.Fatalf("expected at least one managed skill written, got 0; output=%s", buf.String())
	}
	indexPath := filepath.Join(tmp, ".claude", ".weft-managed-index.json")
	if _, err := os.Stat(indexPath); err != nil {
		t.Errorf("expected managed index at %s: %v", indexPath, err)
	}

	// Provenance comment present in every written file.
	for _, e := range entries {
		if !e.IsDir() {
			t.Errorf("expected skill %s to be a directory containing SKILL.md", e.Name())
			continue
		}
		data, err := os.ReadFile(filepath.Join(skillsDir, e.Name(), "SKILL.md"))
		if err != nil {
			t.Errorf("read %s: %v", e.Name(), err)
			continue
		}
		if !bytes.Contains(data, []byte("<!-- weft-managed: source=")) {
			t.Errorf("provenance missing in %s", e.Name())
		}
	}

	// Re-run install — must report "no changes" for the asset path.
	buf.Reset()
	if err := execCmd(t, "install", "--client", "claude-code", "--scope", "project"); err != nil {
		t.Fatalf("re-install: %v", err)
	}
	if !strings.Contains(buf.String(), "claude-code assets: no changes") {
		t.Errorf("expected 'no changes' on re-install, got:\n%s", buf.String())
	}
}

// TestInstallDryRunDoesNotWriteAssets ensures --dry-run lists managed
// asset writes but doesn't actually write them.
func TestInstallDryRunDoesNotWriteAssets(t *testing.T) {
	tmp := t.TempDir()
	_ = os.MkdirAll(filepath.Join(tmp, ".git"), 0o755)
	prevWd, _ := os.Getwd()
	_ = os.Chdir(tmp)
	t.Cleanup(func() { _ = os.Chdir(prevWd) })

	buf, _, cleanup := withInstallTestEnv(t)
	t.Cleanup(cleanup)

	if err := execCmd(t, "install", "--client", "claude-code", "--scope", "project", "--dry-run"); err != nil {
		t.Fatalf("dry-run: %v", err)
	}
	out := buf.String()
	if !strings.Contains(out, "[dry-run]") {
		t.Errorf("expected dry-run marker, got:\n%s", out)
	}
	if !strings.Contains(out, filepath.Join(".claude", "skills", "coordinator-task-discipline", "SKILL.md")) {
		t.Errorf("expected dry-run to plan Agent Skills directory layout, got:\n%s", out)
	}
	if strings.Contains(out, filepath.Join(".claude", "skills", "coordinator-task-discipline.md")) {
		t.Errorf("dry-run planned legacy flat skill path:\n%s", out)
	}
	// No skills directory created.
	if _, err := os.Stat(filepath.Join(tmp, ".claude", "skills")); !os.IsNotExist(err) {
		t.Errorf("dry-run wrote skills dir: %v", err)
	}
	if _, err := os.Stat(filepath.Join(tmp, ".claude", ".weft-managed-index.json")); !os.IsNotExist(err) {
		t.Errorf("dry-run wrote index: %v", err)
	}
}

// TestUninstallRemovesManagedAssetsOnly exercises the uninstall path:
// install with assets, drop a sibling user-authored file, uninstall,
// assert managed files are gone and the user file is preserved.
func TestUninstallRemovesManagedAssetsOnly(t *testing.T) {
	tmp := t.TempDir()
	_ = os.MkdirAll(filepath.Join(tmp, ".git"), 0o755)
	prevWd, _ := os.Getwd()
	_ = os.Chdir(tmp)
	t.Cleanup(func() { _ = os.Chdir(prevWd) })

	_, _, cleanup := withInstallTestEnv(t)
	t.Cleanup(cleanup)

	if err := execCmd(t, "install", "--client", "claude-code", "--scope", "project"); err != nil {
		t.Fatalf("install: %v", err)
	}

	// Seed a sibling user-authored file under .claude/skills.
	userFile := filepath.Join(tmp, ".claude", "skills", "userfile.md")
	if err := os.WriteFile(userFile, []byte("# user authored\n"), 0o600); err != nil {
		t.Fatalf("seed user file: %v", err)
	}

	if err := execCmd(t, "uninstall", "--client", "claude-code", "--scope", "project"); err != nil {
		t.Fatalf("uninstall: %v", err)
	}

	if _, err := os.Stat(userFile); err != nil {
		t.Errorf("user file should be preserved: %v", err)
	}
	if _, err := os.Stat(filepath.Join(tmp, ".claude", ".weft-managed-index.json")); !os.IsNotExist(err) {
		t.Errorf("managed index should be removed by uninstall")
	}
	// The sentinel: any file that ISN'T userfile.md should be gone.
	entries, err := os.ReadDir(filepath.Join(tmp, ".claude", "skills"))
	if err != nil {
		t.Fatalf("read skills dir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "userfile.md" {
		t.Errorf("expected only userfile.md left, got %v", entries)
	}
}

func TestInstallPrunesDisabledWeftLocalSkillOnly(t *testing.T) {
	projectRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(projectRoot, ".git"), 0o755); err != nil {
		t.Fatalf("mkdir .git: %v", err)
	}
	prevWd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	if err := os.Chdir(projectRoot); err != nil {
		t.Fatalf("chdir: %v", err)
	}
	t.Cleanup(func() { _ = os.Chdir(prevWd) })

	buf, home, cleanup := withInstallTestEnv(t)
	t.Cleanup(cleanup)

	if err := execCmd(t, "install", "--client", "claude-code", "--scope", "user"); err != nil {
		t.Fatalf("initial install: %v", err)
	}
	localSkill := filepath.Join(home, ".claude", "skills", "weft-sdlc-workflow", "SKILL.md")
	sdlcSkill := filepath.Join(home, ".claude", "skills", "plan-structure", "SKILL.md")
	assertPathExists(t, localSkill)
	assertPathExists(t, sdlcSkill)

	indexPath := filepath.Join(home, ".claude", ".weft-managed-index.json")
	index := readInstallManagedIndex(t, indexPath)
	if !managedIndexHasSource(index, "weft-local", "weft-sdlc-workflow") {
		t.Fatalf("managed index missing weft-local/weft-sdlc-workflow: %+v", index.Entries)
	}

	if err := execCmd(t, "config", "set", "plugins_disabled", `["weft-local"]`); err != nil {
		t.Fatalf("disable weft-local through config command: %v", err)
	}
	buf.Reset()
	if err := execCmd(t, "install", "--client", "claude-code", "--scope", "user"); err != nil {
		t.Fatalf("install after disabling weft-local: %v", err)
	}
	if !strings.Contains(buf.String(), localSkill) ||
		!strings.Contains(buf.String(), "no longer present in active plugins") {
		t.Fatalf("install output missing targeted AssetRemoval:\n%s", buf.String())
	}
	if _, err := os.Stat(localSkill); !os.IsNotExist(err) {
		t.Fatalf("disabled weft-local skill still exists, stat error = %v", err)
	}
	assertPathExists(t, sdlcSkill)

	index = readInstallManagedIndex(t, indexPath)
	if managedIndexHasSource(index, "weft-local", "weft-sdlc-workflow") {
		t.Fatalf("managed index retained disabled weft-local skill: %+v", index.Entries)
	}
	if !managedIndexHasSource(index, "weft-sdlc", "plan-structure") {
		t.Fatalf("managed index lost surviving weft-sdlc skill: %+v", index.Entries)
	}
}

func assertPathExists(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("expected %s to exist: %v", path, err)
	}
}

func readInstallManagedIndex(t *testing.T, path string) *install.ManagedIndex {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read managed index: %v", err)
	}
	var index install.ManagedIndex
	if err := json.Unmarshal(data, &index); err != nil {
		t.Fatalf("parse managed index: %v", err)
	}
	return &index
}

func managedIndexHasSource(index *install.ManagedIndex, pluginName, sourceID string) bool {
	for _, entry := range index.Entries {
		if entry.SourcePlugin == pluginName && entry.SourceID == sourceID {
			return true
		}
	}
	return false
}
