package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/config"
)

func withConfigCommandTestEnv(t *testing.T) (home, project string) {
	t.Helper()
	home = t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	project = t.TempDir()
	markProjectFixture(t, project)
	originalDir, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	if err := os.Chdir(project); err != nil {
		t.Fatalf("chdir: %v", err)
	}
	t.Cleanup(func() { _ = os.Chdir(originalDir) })
	resetConfigSetFlag(t)
	resetConfigUnsetFlag(t)
	t.Cleanup(func() {
		resetConfigSetFlag(t)
		resetConfigUnsetFlag(t)
	})
	return home, project
}

func resetConfigSetFlag(t *testing.T) {
	t.Helper()
	flag := configSetCmd.Flags().Lookup("user")
	if flag == nil {
		t.Fatal("config set --user flag is not registered")
	}
	if err := flag.Value.Set(flag.DefValue); err != nil {
		t.Fatalf("reset --user flag: %v", err)
	}
	flag.Changed = false
}

func resetConfigUnsetFlag(t *testing.T) {
	t.Helper()
	flag := configUnsetCmd.Flags().Lookup("user")
	if flag == nil {
		t.Fatal("config unset --user flag is not registered")
	}
	if err := flag.Value.Set(flag.DefValue); err != nil {
		t.Fatalf("reset config unset --user flag: %v", err)
	}
	flag.Changed = false
}

func runConfigSet(t *testing.T, userTier bool, key, value string) error {
	t.Helper()
	resetConfigSetFlag(t)
	flag := configSetCmd.Flags().Lookup("user")
	flagValue := "false"
	if userTier {
		flagValue = "true"
	}
	if err := flag.Value.Set(flagValue); err != nil {
		t.Fatalf("set --user flag: %v", err)
	}
	flag.Changed = userTier
	bindProcessProject(t)
	return configSetCmd.RunE(configSetCmd, []string{key, value})
}

func runConfigUnset(t *testing.T, userTier bool, key string) error {
	t.Helper()
	resetConfigUnsetFlag(t)
	flag := configUnsetCmd.Flags().Lookup("user")
	flagValue := "false"
	if userTier {
		flagValue = "true"
	}
	if err := flag.Value.Set(flagValue); err != nil {
		t.Fatalf("set config unset --user flag: %v", err)
	}
	flag.Changed = userTier
	bindProcessProject(t)
	return configUnsetCmd.RunE(configUnsetCmd, []string{key})
}

func captureConfigStdout(t *testing.T, run func() error) (string, error) {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	os.Stdout = w
	runErr := run()
	_ = w.Close()
	os.Stdout = old

	var buf bytes.Buffer
	_, _ = io.Copy(&buf, r)
	_ = r.Close()
	return buf.String(), runErr
}

// TestConfigCommands_HandleAllKeys verifies that the CLI config get/set switch
// statements handle every key returned by config.Keys(). If a new key is added
// to the Config struct and Keys() but the CLI switch statements are not updated,
// this test fails with a clear message pointing to config.go.
func TestConfigCommands_HandleAllKeys(t *testing.T) {
	for _, key := range config.Keys() {
		t.Run("get_recognizes/"+key, func(t *testing.T) {
			withConfigCommandTestEnv(t)
			bindProcessProject(t)
			err := configGetCmd.RunE(configGetCmd, []string{key})
			if err != nil && strings.Contains(err.Error(), "unknown config key") {
				t.Errorf("config get does not handle key %q — update the switch in config.go", key)
			}
		})

		t.Run("set_recognizes/"+key, func(t *testing.T) {
			withConfigCommandTestEnv(t)
			err := runConfigSet(t, false, key, "true")
			if err != nil && strings.Contains(err.Error(), "unknown config key") {
				t.Errorf("config set does not handle key %q — update the switch in config.go", key)
			}
		})

		t.Run("unset_recognizes/"+key, func(t *testing.T) {
			withConfigCommandTestEnv(t)
			err := runConfigUnset(t, false, key)
			if err != nil && strings.Contains(err.Error(), "unknown config key") {
				t.Errorf("config unset does not handle key %q — update config.go", key)
			}
		})
	}
}

// TestParsePluginKey_AllComponents verifies parsePluginKey accepts valid
// component names, including names that are not hard-coded in the CLI.
func TestParsePluginKey_AllComponents(t *testing.T) {
	components := []string{"gates", "resources", "storage", "patterns", "quest", "auth", "meta", "review", "workspace", "telemetry"}
	for _, comp := range components {
		t.Run(comp, func(t *testing.T) {
			name, got, err := parsePluginKey("plugins.myplugin." + comp)
			if err != nil {
				t.Fatalf("parsePluginKey failed for %q: %v", comp, err)
			}
			if name != "myplugin" {
				t.Errorf("plugin name = %q, want %q", name, "myplugin")
			}
			if got != comp {
				t.Errorf("component = %q, want %q", got, comp)
			}
		})
	}

	_, _, err := parsePluginKey("plugins.myplugin.BadName")
	if err == nil {
		t.Error("expected error for invalid component token, got nil")
	}
	if !strings.Contains(err.Error(), "must match") {
		t.Fatalf("unexpected error: %v", err)
	}
}

// TestGetSetPluginComponent_AllComponents verifies get/set round-trip for every
// component key on PluginConfig, including arbitrary plugin-owned components.
func TestGetSetPluginComponent_AllComponents(t *testing.T) {
	components := []string{"gates", "resources", "storage", "patterns", "quest", "auth", "meta", "review", "workspace", "telemetry"}
	for _, comp := range components {
		t.Run(comp, func(t *testing.T) {
			var pc config.PluginConfig

			// Default should be false.
			v := getPluginComponent(pc, comp)
			if v {
				t.Errorf("expected false by default for %q", comp)
			}

			// Set to true.
			pc = setPluginComponent(pc, comp, true)

			v = getPluginComponent(pc, comp)
			if !v {
				t.Errorf("expected true after set for %q", comp)
			}

			pc = setPluginComponent(pc, comp, false)
			if _, ok := pc[comp]; !ok {
				t.Errorf("expected explicit false entry for %q to remain present", comp)
			}
		})
	}
}

func TestConfigSet_PluginComponentsAcceptReviewAndArbitraryNames(t *testing.T) {
	_, tmpDir := withConfigCommandTestEnv(t)

	for _, key := range []string{"plugins.example-cloud.review", "plugins.x.telemetry"} {
		if err := runConfigSet(t, false, key, "true"); err != nil {
			t.Fatalf("config set %s true: %v", key, err)
		}
	}

	cfg, err := config.Load(tmpDir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !cfg.Plugins["example-cloud"]["review"] {
		t.Fatal("plugins.example-cloud.review was not set")
	}
	if !cfg.Plugins["x"]["telemetry"] {
		t.Fatal("plugins.x.telemetry was not set")
	}

	if err := runConfigSet(t, false, "plugins.x.BadName", "true"); err == nil {
		t.Fatal("expected invalid component token to fail")
	}
}

// TestConfigSet_DisablingLastComponent_LoadsClean is a regression for the bug
// where `config set plugins.<p>.<c> false` on a single-component entry left an
// all-false PluginConfig that fails Validate on the next Load — making weft
// refuse to start via a documented command, with no warning at write time. After
// the fix the round-trip Loads cleanly and the now-empty entry is pruned.
func TestConfigSet_DisablingLastComponent_LoadsClean(t *testing.T) {
	_, tmpDir := withConfigCommandTestEnv(t)

	if err := runConfigSet(t, false, "plugins.example-cloud.gates", "true"); err != nil {
		t.Fatalf("config set plugins.example-cloud.gates true: %v", err)
	}
	// Disable the only enabled component. This is the write that used to strand an
	// all-false entry on disk.
	output, err := captureConfigStdout(t, func() error {
		return runConfigSet(t, false, "plugins.example-cloud.gates", "false")
	})
	if err != nil {
		t.Fatalf("config set plugins.example-cloud.gates false: %v", err)
	}
	if output != "plugins.example-cloud.gates=false\n" {
		t.Fatalf("set output = %q, want the canonical persisted value false", output)
	}

	// Decisive assertion: Load must succeed. Before the fix this returned a
	// ValidationError ("no components enabled").
	cfg, err := config.Load(tmpDir)
	if err != nil {
		t.Fatalf("Load after disabling last component must not error, got: %v", err)
	}
	if _, ok := cfg.Plugins["example-cloud"]; ok {
		t.Errorf("plugins.example-cloud has no enabled components and should have been pruned; got %#v", cfg.Plugins["example-cloud"])
	}

	// The top-level key remains present as an empty object so this project tier
	// continues to override any plugins enabled in the user tier.
	data, err := os.ReadFile(filepath.Join(tmpDir, ".weft", "config.json"))
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatalf("unmarshal config: %v", err)
	}
	plugins, present := raw["plugins"].(map[string]any)
	if !present || len(plugins) != 0 {
		t.Fatalf("plugins = %#v (present=%v), want explicitly present empty object", raw["plugins"], present)
	}
}

// TestConfigSet_StringArrayErrorNamesAcceptedForm pins the shared string-array
// parse error: for plugins_disabled, review_roots and a plugin-contributed
// string-list key, the message must show a copy-pasteable accepted JSON array
// built from the value the operator supplied.
func TestConfigSet_StringArrayErrorNamesAcceptedForm(t *testing.T) {
	for _, tc := range []struct {
		key, value, want string
	}{
		{"plugins_disabled", "example-plugin", `["example-plugin"]`},
		{"review_roots", "relative/path", `["relative/path"]`},
	} {
		t.Run(tc.key, func(t *testing.T) {
			withConfigCommandTestEnv(t)
			err := runConfigSet(t, false, tc.key, tc.value)
			if err == nil {
				t.Fatalf("config set %s %q: expected error", tc.key, tc.value)
			}
			if !strings.Contains(err.Error(), "string array") || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %q must name the accepted JSON form %q", err, tc.want)
			}
		})
	}
}

// TestConfigSet_PluginStringListErrorNamesAcceptedForm covers the generic
// plugin-contributed string-array path through parsePluginConfigValue.
func TestConfigSet_PluginStringListErrorNamesAcceptedForm(t *testing.T) {
	_, project := withConfigCommandTestEnv(t)
	seedProjectPlugin(t, project)
	err := runConfigSet(t, false, "acme.roots", "not-json")
	if err == nil {
		t.Fatal("config set acme.roots not-json: expected error")
	}
	if !strings.Contains(err.Error(), "string array") || !strings.Contains(err.Error(), `["not-json"]`) {
		t.Fatalf("error %q must name the accepted JSON form %q", err, `["not-json"]`)
	}
}

// TestConfigSet_ReviewRoots_RejectsRelativePaths verifies that setting
// review_roots with relative paths is rejected with a clear error.
func TestConfigSet_ReviewRoots_RejectsRelativePaths(t *testing.T) {
	withConfigCommandTestEnv(t)

	err := runConfigSet(t, false, "review_roots", `["relative/path"]`)
	if err == nil {
		t.Fatal("expected error for relative review root path")
	}
	if !strings.Contains(err.Error(), "relative/path") {
		t.Errorf("error should mention the bad path, got: %v", err)
	}
}

// TestConfigSet_ReviewRoots_AcceptsAbsolutePaths verifies that setting
// review_roots with absolute paths succeeds.
func TestConfigSet_ReviewRoots_AcceptsAbsolutePaths(t *testing.T) {
	withConfigCommandTestEnv(t)

	err := runConfigSet(t, false, "review_roots", `["/abs/path/one", "/abs/path/two"]`)
	if err != nil {
		t.Fatalf("expected success for absolute review root paths, got: %v", err)
	}
}

func TestConfigGetReviewRootsPreservesJSONStdoutAndClarifiesStderr(t *testing.T) {
	_, project := withConfigCommandTestEnv(t)
	if err := config.WriteKey(project, "review_roots", []string{"/abs/path/one", "/abs/path/two"}); err != nil {
		t.Fatalf("WriteKey(review_roots): %v", err)
	}

	var stdout string
	var runErr error
	stderr := captureStderr(t, func() {
		stdout, runErr = captureConfigStdout(t, func() error {
			bindProcessProject(t)
			return configGetCmd.RunE(configGetCmd, []string{"review_roots"})
		})
	})
	if runErr != nil {
		t.Fatalf("config get review_roots: %v", runErr)
	}
	if stdout != "[\"/abs/path/one\",\"/abs/path/two\"]\n" {
		t.Fatalf("stdout = %q, want unchanged JSON array", stdout)
	}
	if !strings.Contains(stderr, reviewRootsReadoutNote) {
		t.Fatalf("stderr = %q, want configured-vs-effective clarification", stderr)
	}
}

func TestConfigSet_Process_RejectsBooleanValue(t *testing.T) {
	withConfigCommandTestEnv(t)

	err := runConfigSet(t, false, "process", "true")
	if err == nil {
		t.Fatal("expected boolean-like process value to be rejected")
	}
	if !strings.Contains(err.Error(), `process must be a process name, not "true"`) {
		t.Fatalf("unexpected error: %v", err)
	}
}

// TestConfigList_ShowsAllKeys verifies that "config list" output contains every
// key from config.Keys(). If a key is added to Keys() but the list command's
// switch doesn't print it, this test fails.
func TestConfigList_ShowsAllKeys(t *testing.T) {
	withConfigCommandTestEnv(t)
	output, err := captureConfigStdout(t, func() error {
		return configListCmd.RunE(configListCmd, nil)
	})

	if err != nil {
		t.Fatalf("config list failed: %v", err)
	}

	for _, key := range config.Keys() {
		if !strings.Contains(output, key+"=") {
			t.Errorf("config list output missing key %q — update the switch in configListCmd", key)
		}
	}
}

func TestConfigSetUserThenGetEffectiveInsideProject(t *testing.T) {
	home, project := withConfigCommandTestEnv(t)
	if err := os.WriteFile(filepath.Join(project, ".weft", "config.json"), []byte("{}\n"), 0o644); err != nil {
		t.Fatalf("write empty project config: %v", err)
	}

	if err := runConfigSet(t, true, "export.enabled", "true"); err != nil {
		t.Fatalf("config set --user: %v", err)
	}
	userCfg, err := config.Load(home)
	if err != nil {
		t.Fatalf("load user config: %v", err)
	}
	if !userCfg.ExportEnabled {
		t.Fatal("user config did not receive export.enabled=true")
	}

	got, err := captureConfigStdout(t, func() error {
		bindProcessProject(t)
		return configGetCmd.RunE(configGetCmd, []string{"export.enabled"})
	})
	if err != nil {
		t.Fatalf("config get: %v", err)
	}
	if got != "true\n" {
		t.Fatalf("config get output = %q, want true", got)
	}
}

func TestConfigSetUserFlagDoesNotLeakToFollowingPlainSet(t *testing.T) {
	home, project := withConfigCommandTestEnv(t)
	t.Cleanup(func() { rootCmd.SetArgs(nil) })

	output, err := captureConfigStdout(t, func() error {
		rootCmd.SetArgs([]string{"config", "set", "--user", "export.enabled", "true"})
		if err := executeFixtureRoot(t); err != nil {
			return err
		}
		rootCmd.SetArgs([]string{"config", "set", "export.enabled", "false"})
		return executeFixtureRoot(t)
	})
	if err != nil {
		t.Fatalf("consecutive config set commands: %v", err)
	}
	if !strings.Contains(output, "export.enabled=true\n") || !strings.Contains(output, "export.enabled=false\n") {
		t.Fatalf("set output = %q, want both user and project writes", output)
	}

	userCfg, err := config.Load(home)
	if err != nil {
		t.Fatalf("load user config: %v", err)
	}
	if !userCfg.ExportEnabled {
		t.Fatal("plain set reused --user and overwrote the preceding user value")
	}
	projectCfg, err := config.Load(project)
	if err != nil {
		t.Fatalf("load project config: %v", err)
	}
	present, err := config.TierDefinesKey(project, "export.enabled")
	if err != nil {
		t.Fatalf("check project key presence: %v", err)
	}
	if !present || projectCfg.ExportEnabled {
		t.Fatalf("plain set did not write explicit false to project tier: present=%v value=%v", present, projectCfg.ExportEnabled)
	}
}

func TestConfigSetProjectOverridesUserThenGetEffective(t *testing.T) {
	home, _ := withConfigCommandTestEnv(t)
	if err := config.WriteKey(home, "export.enabled", true); err != nil {
		t.Fatalf("write user config: %v", err)
	}

	if err := runConfigSet(t, false, "export.enabled", "false"); err != nil {
		t.Fatalf("config set project: %v", err)
	}
	got, err := captureConfigStdout(t, func() error {
		bindProcessProject(t)
		return configGetCmd.RunE(configGetCmd, []string{"export.enabled"})
	})
	if err != nil {
		t.Fatalf("config get: %v", err)
	}
	if got != "false\n" {
		t.Fatalf("config get output = %q, want false", got)
	}
}

func TestConfigSetProjectWriteDoesNotResolveInvalidUserTier(t *testing.T) {
	home, project := withConfigCommandTestEnv(t)
	userDir := filepath.Join(home, ".weft")
	if err := os.MkdirAll(userDir, 0o755); err != nil {
		t.Fatalf("mkdir user config dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(userDir, "config.json"), []byte(`{"process":"true"}`), 0o644); err != nil {
		t.Fatalf("write invalid user config: %v", err)
	}

	output, err := captureConfigStdout(t, func() error {
		return runConfigSet(t, false, "export.enabled", "true")
	})
	if err != nil {
		t.Fatalf("successful project write reported failure because user tier is invalid: %v", err)
	}
	if output != "export.enabled=true\n" {
		t.Fatalf("set output = %q, want successful project write only", output)
	}
	projectCfg, err := config.Load(project)
	if err != nil {
		t.Fatalf("load written project config: %v", err)
	}
	if !projectCfg.ExportEnabled {
		t.Fatal("project write did not persist export.enabled=true")
	}
}

func TestConfigSetUserShadowedByProjectDisclosesEffectiveValue(t *testing.T) {
	home, project := withConfigCommandTestEnv(t)
	if err := config.WriteKey(project, "export.enabled", false); err != nil {
		t.Fatalf("write project config: %v", err)
	}

	setOutput, err := captureConfigStdout(t, func() error {
		return runConfigSet(t, true, "export.enabled", "true")
	})
	if err != nil {
		t.Fatalf("config set --user: %v", err)
	}
	userCfg, err := config.Load(home)
	if err != nil {
		t.Fatalf("load user config: %v", err)
	}
	if !userCfg.ExportEnabled {
		t.Fatal("--user write did not update the user file")
	}
	projectPath := filepath.Join(project, ".weft", "config.json")
	for _, want := range []string{"note:", projectPath, "also sets export.enabled", "effective value here is false"} {
		if !strings.Contains(setOutput, want) {
			t.Errorf("set output %q missing %q", setOutput, want)
		}
	}

	getOutput, err := captureConfigStdout(t, func() error {
		bindProcessProject(t)
		return configGetCmd.RunE(configGetCmd, []string{"export.enabled"})
	})
	if err != nil {
		t.Fatalf("config get: %v", err)
	}
	if getOutput != "false\n" {
		t.Fatalf("config get output = %q, want project value false", getOutput)
	}
}

func TestConfigSetUserWriteResolveFailureIsNonFatal(t *testing.T) {
	home, project := withConfigCommandTestEnv(t)
	projectPath := filepath.Join(project, ".weft", "config.json")
	if err := os.WriteFile(projectPath, []byte(`{"process":"true"}`), 0o644); err != nil {
		t.Fatalf("write invalid project config: %v", err)
	}

	output, err := captureConfigStdout(t, func() error {
		return runConfigSet(t, true, "export.enabled", "true")
	})
	if err != nil {
		t.Fatalf("successful user write reported failure when effective config could not resolve: %v", err)
	}
	userCfg, err := config.Load(home)
	if err != nil {
		t.Fatalf("load written user config: %v", err)
	}
	if !userCfg.ExportEnabled {
		t.Fatal("user write did not persist export.enabled=true")
	}
	userPath := filepath.Join(home, ".weft", "config.json")
	for _, want := range []string{
		"export.enabled=true",
		"warning:",
		"wrote export.enabled to " + userPath,
		"could not determine the effective value",
		projectPath,
	} {
		if !strings.Contains(output, want) {
			t.Errorf("set output %q missing %q", output, want)
		}
	}
}

func TestConfigSetDottedPluginsDisclosesWholeTierReplacement(t *testing.T) {
	home, project := withConfigCommandTestEnv(t)
	if err := config.WriteKey(home, "plugins", map[string]config.PluginConfig{
		"user-plugin": {"gates": true},
	}); err != nil {
		t.Fatalf("write user plugins: %v", err)
	}

	output, err := captureConfigStdout(t, func() error {
		return runConfigSet(t, false, "plugins.project-plugin.gates", "true")
	})
	if err != nil {
		t.Fatalf("config set dotted plugin: %v", err)
	}
	userPath := filepath.Join(home, ".weft", "config.json")
	for _, want := range []string{
		"plugins.project-plugin.gates=true",
		"plugins is replaced wholesale across project and user tiers",
		userPath,
		"not merged per plugin",
	} {
		if !strings.Contains(output, want) {
			t.Errorf("set output %q missing %q", output, want)
		}
	}

	resolved, err := config.Resolve(project)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if _, present := resolved.Plugins["user-plugin"]; present {
		t.Fatalf("user plugin was deep-merged into project plugins: %#v", resolved.Plugins)
	}
	if !resolved.Plugins["project-plugin"]["gates"] {
		t.Fatalf("project plugin missing from resolved plugins: %#v", resolved.Plugins)
	}
}

func TestConfigUnsetProjectFallsBackToUserTier(t *testing.T) {
	home, project := withConfigCommandTestEnv(t)
	if err := config.WriteKey(home, "process", "user-proc"); err != nil {
		t.Fatalf("write user process: %v", err)
	}
	if err := config.WriteKey(project, "process", "project-proc"); err != nil {
		t.Fatalf("write project process: %v", err)
	}

	before, err := captureConfigStdout(t, func() error {
		bindProcessProject(t)
		return configGetCmd.RunE(configGetCmd, []string{"process"})
	})
	if err != nil {
		t.Fatalf("config get before unset: %v", err)
	}
	if before != "project-proc\n" {
		t.Fatalf("config get before unset = %q, want project-proc", before)
	}

	unsetOutput, err := captureConfigStdout(t, func() error {
		return runConfigUnset(t, false, "process")
	})
	if err != nil {
		t.Fatalf("config unset project process: %v", err)
	}
	if !strings.Contains(unsetOutput, "process=user-proc\n") {
		t.Fatalf("unset output = %q, want inherited user value", unsetOutput)
	}

	after, err := captureConfigStdout(t, func() error {
		bindProcessProject(t)
		return configGetCmd.RunE(configGetCmd, []string{"process"})
	})
	if err != nil {
		t.Fatalf("config get after unset: %v", err)
	}
	if after != "user-proc\n" {
		t.Fatalf("config get after unset = %q, want user-proc", after)
	}

	resolved, err := config.Resolve(project)
	if err != nil {
		t.Fatalf("Resolve after unset: %v", err)
	}
	if resolved.Process != "user-proc" {
		t.Fatalf("resolved process = %q, want user-proc", resolved.Process)
	}
	if got := resolved.KeySources["process"]; got != config.ScopeUser {
		t.Fatalf("process source = %q, want %q", got, config.ScopeUser)
	}
}

func TestConfigUnsetKeyDefinedAtNeitherTierReportsCompiledDefault(t *testing.T) {
	_, _ = withConfigCommandTestEnv(t)

	output, err := captureConfigStdout(t, func() error {
		return runConfigUnset(t, false, "export.enabled")
	})
	if err != nil {
		t.Fatalf("config unset absent export.enabled: %v", err)
	}
	for _, want := range []string{
		"export.enabled=false\n",
		"export.enabled is not set in either tier; the built-in default applies",
	} {
		if !strings.Contains(output, want) {
			t.Errorf("unset output %q missing %q", output, want)
		}
	}

	// The acceptance criterion is phrased in terms of config get, so assert on
	// config get and not only on the unset command's own report.
	got, err := captureConfigStdout(t, func() error {
		bindProcessProject(t)
		return configGetCmd.RunE(configGetCmd, []string{"export.enabled"})
	})
	if err != nil {
		t.Fatalf("config get after unset: %v", err)
	}
	if got != "false\n" {
		t.Fatalf("config get after unset = %q, want the compiled default false", got)
	}
}

func TestConfigUnsetAbsentKeySucceeds(t *testing.T) {
	_, project := withConfigCommandTestEnv(t)
	projectPath := filepath.Join(project, ".weft", "config.json")

	output, err := captureConfigStdout(t, func() error {
		return runConfigUnset(t, false, "process")
	})
	if err != nil {
		t.Fatalf("config unset absent process: %v", err)
	}
	if !strings.Contains(output, "process was not set") {
		t.Fatalf("unset output = %q, want absent-key note", output)
	}
	if _, statErr := os.Stat(projectPath); !os.IsNotExist(statErr) {
		t.Fatalf("absent unset created project config or returned unexpected stat error: %v", statErr)
	}
}

func TestConfigUnsetUserFlagTargetsUserTier(t *testing.T) {
	home, project := withConfigCommandTestEnv(t)
	if err := config.WriteKey(home, "process", "user-proc"); err != nil {
		t.Fatalf("write user process: %v", err)
	}
	if err := config.WriteKey(project, "process", "project-proc"); err != nil {
		t.Fatalf("write project process: %v", err)
	}
	projectPath := filepath.Join(project, ".weft", "config.json")
	projectBefore, err := os.ReadFile(projectPath)
	if err != nil {
		t.Fatalf("read project config before unset: %v", err)
	}

	if _, err := captureConfigStdout(t, func() error {
		return runConfigUnset(t, true, "process")
	}); err != nil {
		t.Fatalf("config unset --user process: %v", err)
	}
	userDefines, err := config.TierDefinesKey(home, "process")
	if err != nil {
		t.Fatalf("check user process presence: %v", err)
	}
	if userDefines {
		t.Fatal("--user unset left process in the user tier")
	}
	projectDefines, err := config.TierDefinesKey(project, "process")
	if err != nil {
		t.Fatalf("check project process presence: %v", err)
	}
	if !projectDefines {
		t.Fatal("--user unset removed process from the project tier")
	}
	projectAfter, err := os.ReadFile(projectPath)
	if err != nil {
		t.Fatalf("read project config after unset: %v", err)
	}
	if !bytes.Equal(projectAfter, projectBefore) {
		t.Fatalf("--user unset changed project file:\nbefore=%q\nafter=%q", projectBefore, projectAfter)
	}
}

func TestConfigUnsetUserFlagDoesNotLeakToFollowingPlainUnset(t *testing.T) {
	home, project := withConfigCommandTestEnv(t)
	t.Cleanup(func() { rootCmd.SetArgs(nil) })
	if err := config.WriteKey(home, "process", "user-proc"); err != nil {
		t.Fatalf("write user process: %v", err)
	}
	if err := config.WriteKey(home, "export.enabled", true); err != nil {
		t.Fatalf("write user sibling: %v", err)
	}
	if err := config.WriteKey(project, "process", "project-proc"); err != nil {
		t.Fatalf("write project process: %v", err)
	}

	var userAfterFirst []byte
	output, err := captureConfigStdout(t, func() error {
		rootCmd.SetArgs([]string{"config", "unset", "--user", "process"})
		if err := executeFixtureRoot(t); err != nil {
			return err
		}
		var readErr error
		userAfterFirst, readErr = os.ReadFile(filepath.Join(home, ".weft", "config.json"))
		if readErr != nil {
			return readErr
		}
		rootCmd.SetArgs([]string{"config", "unset", "process"})
		return executeFixtureRoot(t)
	})
	if err != nil {
		t.Fatalf("consecutive config unset commands: %v", err)
	}
	if !strings.Contains(output, "process=project-proc\n") || !strings.Contains(output, "process=\n") {
		t.Fatalf("unset output = %q, want project fallback then compiled default", output)
	}

	userAfterSecond, err := os.ReadFile(filepath.Join(home, ".weft", "config.json"))
	if err != nil {
		t.Fatalf("read user config after second unset: %v", err)
	}
	if !bytes.Equal(userAfterSecond, userAfterFirst) {
		t.Fatalf("plain unset reused --user and changed user file:\nafter first=%q\nafter second=%q", userAfterFirst, userAfterSecond)
	}
	projectDefines, err := config.TierDefinesKey(project, "process")
	if err != nil {
		t.Fatalf("check project process presence: %v", err)
	}
	if projectDefines {
		t.Fatal("plain unset did not remove the project process key")
	}
	userDefines, err := config.TierDefinesKey(home, "process")
	if err != nil {
		t.Fatalf("check user process presence: %v", err)
	}
	if userDefines {
		t.Fatal("first --user unset did not remove the user process key")
	}
}

func TestConfigUnsetPreservesNonGenericKeys(t *testing.T) {
	_, project := withConfigCommandTestEnv(t)
	path := filepath.Join(project, ".weft", "config.json")
	beforeBytes := []byte("{\n  \"auth.api_url\": \"https://example.test\",\n  \"process\": \"project-proc\"\n}\n")
	if err := os.WriteFile(path, beforeBytes, 0o644); err != nil {
		t.Fatalf("write project config: %v", err)
	}
	var before map[string]json.RawMessage
	if err := json.Unmarshal(beforeBytes, &before); err != nil {
		t.Fatalf("unmarshal before config: %v", err)
	}

	if _, err := captureConfigStdout(t, func() error {
		return runConfigUnset(t, false, "process")
	}); err != nil {
		t.Fatalf("config unset process: %v", err)
	}
	afterBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read project config after unset: %v", err)
	}
	var after map[string]json.RawMessage
	if err := json.Unmarshal(afterBytes, &after); err != nil {
		t.Fatalf("unmarshal after config: %v", err)
	}
	if _, present := after["process"]; present {
		t.Fatal("process remains after unset")
	}
	if !bytes.Equal(after["auth.api_url"], before["auth.api_url"]) {
		t.Fatalf("auth.api_url changed:\nbefore=%s\nafter=%s", before["auth.api_url"], after["auth.api_url"])
	}
}

func TestConfigUnsetPluginsInheritsWhileSetEmptyPluginsOverrides(t *testing.T) {
	home, project := withConfigCommandTestEnv(t)
	userPlugins := map[string]config.PluginConfig{
		"p": {"gates": true},
	}
	if err := config.WriteKey(home, "plugins", userPlugins); err != nil {
		t.Fatalf("write user plugins: %v", err)
	}
	if _, err := captureConfigStdout(t, func() error {
		return runConfigSet(t, false, "plugins", `{}`)
	}); err != nil {
		t.Fatalf("config set plugins {}: %v", err)
	}
	resolved, err := config.Resolve(project)
	if err != nil {
		t.Fatalf("Resolve after empty project plugins: %v", err)
	}
	if resolved.Plugins == nil || len(resolved.Plugins) != 0 {
		t.Fatalf("resolved plugins = %#v, want explicit empty project override", resolved.Plugins)
	}
	if got := resolved.KeySources["plugins"]; got != config.ScopeProject {
		t.Fatalf("plugins source = %q, want project", got)
	}

	if _, err := captureConfigStdout(t, func() error {
		return runConfigUnset(t, false, "plugins")
	}); err != nil {
		t.Fatalf("config unset plugins: %v", err)
	}
	resolved, err = config.Resolve(project)
	if err != nil {
		t.Fatalf("Resolve after project plugins unset: %v", err)
	}
	if !reflect.DeepEqual(resolved.Plugins, userPlugins) {
		t.Fatalf("resolved plugins = %#v, want inherited user plugins %#v", resolved.Plugins, userPlugins)
	}
	if got := resolved.KeySources["plugins"]; got != config.ScopeUser {
		t.Fatalf("plugins source = %q, want user", got)
	}
}

func TestConfigUnsetRejectsDottedPluginComponent(t *testing.T) {
	_, project := withConfigCommandTestEnv(t)
	key := "plugins.example.gates"

	err := runConfigUnset(t, false, key)
	if err == nil {
		t.Fatal("config unset accepted a dotted plugin component")
	}
	for _, want := range []string{
		"plugins is stored as one value",
		"`weft config set " + key + " false`",
		"`weft config unset plugins`",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q missing %q", err, want)
		}
	}
	if _, statErr := os.Stat(filepath.Join(project, ".weft", "config.json")); !os.IsNotExist(statErr) {
		t.Fatalf("rejected dotted unset wrote config or returned unexpected stat error: %v", statErr)
	}
}

func TestConfigHelpDocumentsTierSemantics(t *testing.T) {
	for _, cmd := range []*cobra.Command{configCmd, configGetCmd, configListCmd, configSetCmd, configUnsetCmd} {
		for _, phrase := range []string{
			"project config",
			"user config",
			"Presence decides",
			"never merged plugin-by-plugin",
			"--user writes the user config",
			"effective resolved values",
		} {
			if !strings.Contains(cmd.Long, phrase) {
				t.Errorf("%s Long help missing %q", cmd.CommandPath(), phrase)
			}
		}
	}
}

// TestConfigSet_DesignEnforcementEnabled_Rejected pins the contract that the
// design-enforcement flag is NOT a host config key: both set and get reject it
// as unknown. This guards against the flag silently becoming accepted-but-inert
// again — the exact failure class that let it lie for so long. Design
// enforcement is controlled by process definitions, not host config.
func TestConfigSet_DesignEnforcementEnabled_Rejected(t *testing.T) {
	withConfigCommandTestEnv(t)

	setErr := runConfigSet(t, false, "design.enforcement_enabled", "false")
	if setErr == nil || !strings.Contains(setErr.Error(), "unknown config key") {
		t.Fatalf("config set design.enforcement_enabled: err = %v, want unknown config key", setErr)
	}

	bindProcessProject(t)
	getErr := configGetCmd.RunE(configGetCmd, []string{"design.enforcement_enabled"})
	if getErr == nil || !strings.Contains(getErr.Error(), "unknown config key") {
		t.Fatalf("config get design.enforcement_enabled: err = %v, want unknown config key", getErr)
	}
}
