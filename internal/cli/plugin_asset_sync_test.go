package cli

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/pflag"
	"wefthq.dev/weft/internal/config"
)

// --- helpers -------------------------------------------------------------

// writeTestPluginSource writes a minimal local plugin source tree that
// declares one bundle skill. When withSkillFile is false the declared
// skills/<stem>.md is intentionally omitted so the post-install sync fails at
// render time (the real declared-but-unstaged bundle.skills[].path hazard).
func writeTestPluginSource(t *testing.T, name, stem string, withSkillFile bool) string {
	t.Helper()
	src := t.TempDir()
	manifest := "" +
		"name: " + name + "\n" +
		"version: 1.0.0\n" +
		"transport: stdio\n" +
		"binary: bin/" + name + "\n" +
		"bundle:\n" +
		"  skills:\n" +
		"    - id: " + stem + "\n" +
		"      path: skills/" + stem + ".md\n" +
		"      install_as: " + stem + "\n" +
		"      description: a test skill for auto-sync\n"
	if err := os.WriteFile(filepath.Join(src, "plugin.yaml"), []byte(manifest), 0o644); err != nil {
		t.Fatalf("write plugin.yaml: %v", err)
	}
	if withSkillFile {
		skillsDir := filepath.Join(src, "skills")
		if err := os.MkdirAll(skillsDir, 0o755); err != nil {
			t.Fatalf("mkdir skills: %v", err)
		}
		body := "---\nname: " + stem + "\ndescription: a test skill for auto-sync\n---\n# " + stem + "\nHello from the test plugin.\n"
		if err := os.WriteFile(filepath.Join(skillsDir, stem+".md"), []byte(body), 0o644); err != nil {
			t.Fatalf("write skill: %v", err)
		}
	}
	return src
}

// resetPluginFlags clears sticky cobra flag state on the plugin install/remove
// subcommands so a --no-sync-assets set by one case does not leak into another.
func resetPluginFlags(t *testing.T) {
	t.Helper()
	for _, path := range [][]string{{"plugin", "install"}, {"plugin", "remove"}} {
		cmd, _, err := rootCmd.Find(path)
		if err != nil {
			t.Fatalf("find %v: %v", path, err)
		}
		cmd.Flags().VisitAll(func(f *pflag.Flag) {
			_ = f.Value.Set(f.DefValue)
			f.Changed = false
		})
	}
}

func sha256Hex(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func withAssetSyncTestEnv(t *testing.T) (*bytes.Buffer, string) {
	t.Helper()
	buf, home, cleanup := withInstallTestEnv(t)
	t.Cleanup(cleanup)
	t.Setenv("USERPROFILE", home)
	resetConfigSetFlag(t)
	t.Cleanup(func() { resetConfigSetFlag(t) })
	return buf, home
}

// --- tests ---------------------------------------------------------------

// TestAutoSync_ConfiguredClientGetsAssets: a client the user already onboarded
// receives a newly installed plugin's skill after `weft plugin install`, with
// no manual `weft install`, and the change is reported.
func TestAutoSync_ConfiguredClientGetsAssets(t *testing.T) {
	buf, home := withAssetSyncTestEnv(t)
	proj := t.TempDir()
	_ = os.MkdirAll(filepath.Join(proj, ".git"), 0o755)
	prevWd, _ := os.Getwd()
	_ = os.Chdir(proj)
	t.Cleanup(func() { _ = os.Chdir(prevWd) })

	// Onboard claude-code (creates a non-empty managed index).
	if err := execCmd(t, "install", "--client", "claude-code"); err != nil {
		t.Fatalf("onboard: %v", err)
	}
	buf.Reset()

	src := writeTestPluginSource(t, "sync-test-plugin", "sync-test-skill", true)
	resetPluginFlags(t)
	rootCmd.SetArgs([]string{"plugin", "install", src})
	if err := executeFixtureRoot(t); err != nil {
		t.Fatalf("plugin install: %v", err)
	}

	got := buf.String()
	// The claude-code sync must report our skill as an addition.
	if !strings.Contains(got, "sync-test-plugin/sync-test-skill") {
		t.Errorf("expected sync report to name the new skill, got:\n%s", got)
	}
	if !strings.Contains(got, "syncing claude-code assets (user)") {
		t.Errorf("expected claude-code sync header, got:\n%s", got)
	}
	// The file must physically land in ~/.claude without a manual `weft install`.
	skillFile := filepath.Join(home, ".claude", "skills", "sync-test-skill", "SKILL.md")
	if _, err := os.Stat(skillFile); err != nil {
		t.Fatalf("skill not synced to configured client: %v", err)
	}
}

// TestAutoSync_UnconfiguredClientUntouched is the invariant test: a client with
// NO managed index is left completely untouched — no dir, no index, no output.
func TestAutoSync_UnconfiguredClientUntouched(t *testing.T) {
	buf, home := withAssetSyncTestEnv(t)
	proj := t.TempDir()
	_ = os.MkdirAll(filepath.Join(proj, ".git"), 0o755)
	prevWd, _ := os.Getwd()
	_ = os.Chdir(proj)
	t.Cleanup(func() { _ = os.Chdir(prevWd) })

	// Onboard ONLY claude-code. gemini/cursor/opencode/codex are never onboarded.
	if err := execCmd(t, "install", "--client", "claude-code"); err != nil {
		t.Fatalf("onboard: %v", err)
	}
	buf.Reset()

	src := writeTestPluginSource(t, "sync-test-plugin", "sync-test-skill", true)
	resetPluginFlags(t)
	rootCmd.SetArgs([]string{"plugin", "install", src})
	if err := executeFixtureRoot(t); err != nil {
		t.Fatalf("plugin install: %v", err)
	}

	got := buf.String()
	for _, client := range []string{"gemini", "cursor", "opencode", "codex"} {
		if strings.Contains(got, "syncing "+client+" assets") {
			t.Errorf("auto-sync expanded into unconfigured client %q; output:\n%s", client, got)
		}
	}
	// No config dirs may have been created for the unconfigured clients.
	for _, dir := range []string{".gemini", ".cursor", filepath.Join(".config", "opencode"), ".codex"} {
		p := filepath.Join(home, dir)
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("auto-sync created config dir for unconfigured client: %s (err=%v)", p, err)
		}
	}
}

// TestAutoSync_NoSyncAssetsFlagOptsOut: --no-sync-assets suppresses the sync.
func TestAutoSync_NoSyncAssetsFlagOptsOut(t *testing.T) {
	buf, home := withAssetSyncTestEnv(t)
	proj := t.TempDir()
	_ = os.MkdirAll(filepath.Join(proj, ".git"), 0o755)
	prevWd, _ := os.Getwd()
	_ = os.Chdir(proj)
	t.Cleanup(func() { _ = os.Chdir(prevWd) })

	if err := execCmd(t, "install", "--client", "claude-code"); err != nil {
		t.Fatalf("onboard: %v", err)
	}
	buf.Reset()

	src := writeTestPluginSource(t, "sync-test-plugin", "sync-test-skill", true)
	resetPluginFlags(t)
	rootCmd.SetArgs([]string{"plugin", "install", "--no-sync-assets", src})
	if err := executeFixtureRoot(t); err != nil {
		t.Fatalf("plugin install: %v", err)
	}

	if got := buf.String(); strings.Contains(got, "syncing claude-code assets") {
		t.Errorf("--no-sync-assets did not suppress sync; output:\n%s", got)
	}
	skillFile := filepath.Join(home, ".claude", "skills", "sync-test-skill", "SKILL.md")
	if _, err := os.Stat(skillFile); !os.IsNotExist(err) {
		t.Errorf("--no-sync-assets still synced the skill: %v", err)
	}
}

// TestAutoSync_ConfigOptOut: install.auto_sync_disabled=true suppresses the sync.
func TestAutoSync_ConfigOptOut(t *testing.T) {
	buf, home := withAssetSyncTestEnv(t)
	proj := t.TempDir()
	_ = os.MkdirAll(filepath.Join(proj, ".git"), 0o755)
	prevWd, _ := os.Getwd()
	_ = os.Chdir(proj)
	t.Cleanup(func() { _ = os.Chdir(prevWd) })

	if err := execCmd(t, "install", "--client", "claude-code"); err != nil {
		t.Fatalf("onboard: %v", err)
	}
	// Set the config opt-out.
	resetPluginFlags(t)
	rootCmd.SetArgs([]string{"config", "set", "install.auto_sync_disabled", "true"})
	if err := executeFixtureRoot(t); err != nil {
		t.Fatalf("config set: %v", err)
	}
	buf.Reset()

	src := writeTestPluginSource(t, "sync-test-plugin", "sync-test-skill", true)
	resetPluginFlags(t)
	rootCmd.SetArgs([]string{"plugin", "install", src})
	if err := executeFixtureRoot(t); err != nil {
		t.Fatalf("plugin install: %v", err)
	}

	if got := buf.String(); strings.Contains(got, "syncing claude-code assets") {
		t.Errorf("config opt-out did not suppress sync; output:\n%s", got)
	}
	skillFile := filepath.Join(home, ".claude", "skills", "sync-test-skill", "SKILL.md")
	if _, err := os.Stat(skillFile); !os.IsNotExist(err) {
		t.Errorf("config opt-out still synced the skill: %v", err)
	}
}

// TestAutoSync_UserTierConfigOptOutHonoredInsideProject is the end-to-end
// regression for user-global opt-outs being ignored whenever a project config
// existed but omitted install.auto_sync_disabled.
func TestAutoSync_UserTierConfigOptOutHonoredInsideProject(t *testing.T) {
	buf, home := withAssetSyncTestEnv(t)
	proj := t.TempDir()
	_ = os.MkdirAll(filepath.Join(proj, ".git"), 0o755)
	_ = os.MkdirAll(filepath.Join(proj, ".weft"), 0o755)
	if err := os.WriteFile(filepath.Join(proj, ".weft", "config.json"), []byte("{}\n"), 0o644); err != nil {
		t.Fatalf("write project config: %v", err)
	}
	prevWd, _ := os.Getwd()
	_ = os.Chdir(proj)
	t.Cleanup(func() { _ = os.Chdir(prevWd) })

	if err := execCmd(t, "install", "--client", "claude-code"); err != nil {
		t.Fatalf("onboard: %v", err)
	}
	if err := config.WriteKey(home, "install.auto_sync_disabled", true); err != nil {
		t.Fatalf("write user opt-out: %v", err)
	}
	buf.Reset()

	src := writeTestPluginSource(t, "user-opt-out-plugin", "user-opt-out-skill", true)
	resetPluginFlags(t)
	rootCmd.SetArgs([]string{"plugin", "install", src})
	if err := executeFixtureRoot(t); err != nil {
		t.Fatalf("plugin install: %v", err)
	}

	if got := buf.String(); strings.Contains(got, "syncing claude-code assets") {
		t.Errorf("user-tier opt-out did not suppress sync inside project; output:\n%s", got)
	}
	skillFile := filepath.Join(home, ".claude", "skills", "user-opt-out-skill", "SKILL.md")
	if _, err := os.Stat(skillFile); !os.IsNotExist(err) {
		t.Errorf("user-tier opt-out still synced the skill: %v", err)
	}
}

func TestAutoSync_ProjectFalseOverridesUserTrue(t *testing.T) {
	buf, home := withAssetSyncTestEnv(t)
	proj := t.TempDir()
	_ = os.MkdirAll(filepath.Join(proj, ".git"), 0o755)
	prevWd, _ := os.Getwd()
	_ = os.Chdir(proj)
	t.Cleanup(func() { _ = os.Chdir(prevWd) })

	if err := execCmd(t, "install", "--client", "claude-code"); err != nil {
		t.Fatalf("onboard: %v", err)
	}
	if err := config.WriteKey(home, "install.auto_sync_disabled", true); err != nil {
		t.Fatalf("write user opt-out: %v", err)
	}
	resetConfigSetFlag(t)
	rootCmd.SetArgs([]string{"config", "set", "install.auto_sync_disabled", "false"})
	if err := executeFixtureRoot(t); err != nil {
		t.Fatalf("write explicit project override through config set: %v", err)
	}
	buf.Reset()

	src := writeTestPluginSource(t, "project-override-plugin", "project-override-skill", true)
	resetPluginFlags(t)
	rootCmd.SetArgs([]string{"plugin", "install", src})
	if err := executeFixtureRoot(t); err != nil {
		t.Fatalf("plugin install: %v", err)
	}

	if got := buf.String(); !strings.Contains(got, "syncing claude-code assets (user)") {
		t.Errorf("explicit project false did not re-enable sync; output:\n%s", got)
	}
	skillFile := filepath.Join(home, ".claude", "skills", "project-override-skill", "SKILL.md")
	if _, err := os.Stat(skillFile); err != nil {
		t.Fatalf("project false override did not sync the skill: %v", err)
	}
}

// TestAutoSync_UserEditedAssetPreserved: a hand-edited managed skill is NOT
// clobbered by a subsequent plugin install. It survives byte-identical, is
// reported as drift, and the install still succeeds.
func TestAutoSync_UserEditedAssetPreserved(t *testing.T) {
	buf, home := withAssetSyncTestEnv(t)
	proj := t.TempDir()
	_ = os.MkdirAll(filepath.Join(proj, ".git"), 0o755)
	prevWd, _ := os.Getwd()
	_ = os.Chdir(proj)
	t.Cleanup(func() { _ = os.Chdir(prevWd) })

	// Onboard claude-code and install a plugin so a managed skill exists.
	if err := execCmd(t, "install", "--client", "claude-code"); err != nil {
		t.Fatalf("onboard: %v", err)
	}
	src := writeTestPluginSource(t, "sync-test-plugin", "sync-test-skill", true)
	resetPluginFlags(t)
	rootCmd.SetArgs([]string{"plugin", "install", src})
	if err := executeFixtureRoot(t); err != nil {
		t.Fatalf("first plugin install: %v", err)
	}

	// Hand-edit the managed skill file.
	skillFile := filepath.Join(home, ".claude", "skills", "sync-test-skill", "SKILL.md")
	edited := "USER HAND EDIT — do not clobber\n"
	if err := os.WriteFile(skillFile, []byte(edited), 0o644); err != nil {
		t.Fatalf("hand-edit skill: %v", err)
	}
	beforeHash := sha256Hex(t, skillFile)
	buf.Reset()

	// Install a SECOND plugin; the re-sync must not touch the edited file.
	src2 := writeTestPluginSource(t, "sync-test-plugin-two", "sync-test-skill-two", true)
	resetPluginFlags(t)
	rootCmd.SetArgs([]string{"plugin", "install", src2})
	if err := executeFixtureRoot(t); err != nil {
		t.Fatalf("second plugin install must still succeed with a drifted asset present: %v", err)
	}

	afterHash := sha256Hex(t, skillFile)
	if beforeHash != afterHash {
		t.Fatalf("hand-edited asset was clobbered: before=%s after=%s", beforeHash, afterHash)
	}
	if got := string(mustRead(t, skillFile)); got != edited {
		t.Fatalf("hand-edited asset content changed: %q", got)
	}
	if got := buf.String(); !strings.Contains(got, "drift") || !strings.Contains(got, "sync-test-skill/SKILL.md") {
		t.Errorf("expected drift report for the edited asset, got:\n%s", got)
	}
}

// TestAutoSync_FailureIsNonFatal: when the post-install sync fails (a declared
// bundle.skills[].path that was never staged), the plugin stays installed, the
// command still succeeds, and the user is told installed-but-unsynced.
func TestAutoSync_FailureIsNonFatal(t *testing.T) {
	buf, home := withAssetSyncTestEnv(t)
	proj := t.TempDir()
	_ = os.MkdirAll(filepath.Join(proj, ".git"), 0o755)
	prevWd, _ := os.Getwd()
	_ = os.Chdir(proj)
	t.Cleanup(func() { _ = os.Chdir(prevWd) })

	if err := execCmd(t, "install", "--client", "claude-code"); err != nil {
		t.Fatalf("onboard: %v", err)
	}
	buf.Reset()

	// withSkillFile=false: the manifest declares skills/<stem>.md but the file
	// is never staged, so render fails with ENOENT.
	src := writeTestPluginSource(t, "broken-plugin", "broken-skill", false)
	resetPluginFlags(t)
	rootCmd.SetArgs([]string{"plugin", "install", src})
	if err := executeFixtureRoot(t); err != nil {
		t.Fatalf("a sync failure must NOT fail the install command: %v", err)
	}

	// Plugin must still be installed on disk.
	if _, err := os.Stat(filepath.Join(home, ".weft", "plugins", "broken-plugin", "plugin.yaml")); err != nil {
		t.Fatalf("plugin was not installed / was rolled back: %v", err)
	}
	got := buf.String()
	if !strings.Contains(got, "asset sync failed") {
		t.Errorf("failure not reported to user; output:\n%s", got)
	}
	if !strings.Contains(got, "run 'weft install' to retry") {
		t.Errorf("retry guidance not shown; output:\n%s", got)
	}
}

// TestAutoSync_RemovePrunes: `weft plugin remove` prunes the removed plugin's
// managed assets from a configured client while leaving co-installed assets.
func TestAutoSync_RemovePrunes(t *testing.T) {
	buf, home := withAssetSyncTestEnv(t)
	proj := t.TempDir()
	_ = os.MkdirAll(filepath.Join(proj, ".git"), 0o755)
	prevWd, _ := os.Getwd()
	_ = os.Chdir(proj)
	t.Cleanup(func() { _ = os.Chdir(prevWd) })

	if err := execCmd(t, "install", "--client", "claude-code"); err != nil {
		t.Fatalf("onboard: %v", err)
	}
	// Install two plugins.
	srcA := writeTestPluginSource(t, "plugin-a", "skill-a", true)
	srcB := writeTestPluginSource(t, "plugin-b", "skill-b", true)
	for _, s := range []string{srcA, srcB} {
		resetPluginFlags(t)
		rootCmd.SetArgs([]string{"plugin", "install", s})
		if err := executeFixtureRoot(t); err != nil {
			t.Fatalf("install %s: %v", s, err)
		}
	}
	skillA := filepath.Join(home, ".claude", "skills", "skill-a", "SKILL.md")
	skillB := filepath.Join(home, ".claude", "skills", "skill-b", "SKILL.md")
	if _, err := os.Stat(skillA); err != nil {
		t.Fatalf("skill-a not synced pre-remove: %v", err)
	}
	if _, err := os.Stat(skillB); err != nil {
		t.Fatalf("skill-b not synced pre-remove: %v", err)
	}
	buf.Reset()

	// Remove plugin-a; its asset must be pruned, plugin-b's must remain.
	resetPluginFlags(t)
	rootCmd.SetArgs([]string{"plugin", "remove", "plugin-a"})
	if err := executeFixtureRoot(t); err != nil {
		t.Fatalf("plugin remove: %v", err)
	}

	if _, err := os.Stat(skillA); !os.IsNotExist(err) {
		t.Errorf("skill-a was not pruned after plugin remove: %v", err)
	}
	if _, err := os.Stat(skillB); err != nil {
		t.Errorf("skill-b (co-installed) was incorrectly pruned: %v", err)
	}
	if got := buf.String(); !strings.Contains(got, "skill-a") {
		t.Errorf("prune not reported; output:\n%s", got)
	}
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return data
}
