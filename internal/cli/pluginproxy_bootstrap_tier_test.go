package cli

// The tier half of the bootstrap contract.
//
// pluginproxy_bootstrap_test.go pins what bootstrapToolsForDiscoveredPlugin
// does with a plugin it is HANDED. This file pins which plugins it is handed at
// all — the half the defect actually lived in. The bootstrap used
// plugin.DiscoverEmbedded, so the pre-dispatch tree (what `weft <tool> <action>
// --help` renders, because cobra resolves the command path before
// PersistentPreRunE boots the App) could only ever show embedded schemas, while
// dispatch used the authoritative ActiveBundleTools() selection. Reverting the
// call to DiscoverEmbedded compiles, leaves every unit test in the sibling file
// green, and silently restores the defect. This test is what refuses it.
//
// It asserts on bootstrapProxyToolSet rather than bootstrapEmbeddedProxyTools
// deliberately: the latter calls pluginproxy.Register, which mutates
// process-global state — the proxy's tool registry AND the parent of every
// host-owned static subcommand (`tasks dispatch`, `tasks watch`). Registering
// onto a throwaway rootCmd re-parents those and cannot put them back, which
// breaks unrelated tests later in the package run.

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"wefthq.dev/weft/internal/app"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/testutil/runtimeenv"
)

const coreHelpResolverTrace = "WEFT_TEST_CORE_HELP_RESOLVER"

func TestBootstrapHelpExcludesDisabledEmbeddedPlugin(t *testing.T) {
	for _, tc := range []struct {
		name, config string
		args         []string
		gitOnly      bool
		wantEpics    bool
		wantWarnings int
	}{
		{name: "disabled", config: `{"plugins_disabled":["weft-local"]}`},
		{name: "enabled", config: `{}`, wantEpics: true},
		{name: "invalid_config", config: `{"plugins_disabled":`, wantWarnings: 1},
		{name: "git_only", gitOnly: true, wantEpics: true},
		{name: "ordinary", config: `{}`, args: []string{"config", "list"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			project := canonicalTempDir(t)
			if tc.gitOnly {
				if err := os.Mkdir(filepath.Join(project, ".git"), 0700); err != nil {
					t.Fatal(err)
				}
			} else {
				markProjectFixture(t, project)
				disabledWriteConfig(t, project, tc.config)
			}
			t.Setenv("HOME", t.TempDir())
			t.Setenv("WEFT_PROJECT_ROOT", project)
			t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
			t.Setenv("WEFT_LOG_LEVEL", "warn")
			t.Setenv(coreHelpResolverTrace, "1")

			// Use a fresh process for each help tree. Register can re-parent
			// host subcommands and mutate the shared proxy registry.
			binary, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			args := tc.args
			if args == nil {
				args = []string{"--help"}
			}
			childArgs := append([]string{"-test.run=^TestDisabledPluginCLIChild$", "--", "--disabled-policy-cli"}, args...)
			cmd := exec.CommandContext(t.Context(), binary, childArgs...)
			cmd.Dir = project
			cmd.Env = runtimeenv.WorkerEnv(os.Environ())
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("weft %v: %v\n%s", args, err, stderr.String())
			}
			calls := strings.Count(stderr.String(), "core help declarations resolved")
			if tc.args != nil {
				if calls != 0 {
					t.Fatalf("ordinary invocation resolved core help declarations %d times, want 0", calls)
				}
				return
			}
			if !strings.Contains(string(out), "\n  config ") {
				t.Fatalf("weft --help did not render the config command:\n%s", out)
			}
			wantQuest := !tc.gitOnly
			wantCalls := 0
			if wantQuest {
				wantCalls = 1
			}
			if got := strings.Contains(string(out), "\n  quest "); got != wantQuest {
				t.Errorf("weft --help lists quest = %t, want %t", got, wantQuest)
			}
			if calls != wantCalls {
				t.Errorf("help resolved core help declarations %d times, want %d", calls, wantCalls)
			}
			// Both the bundled and embedded copies are named weft-local,
			// the only built-in plugin declaring the epics command.
			if got := strings.Contains(string(out), "\n  epics "); got != tc.wantEpics {
				t.Fatalf("weft --help lists epics = %t with weft-local %s, want %t", got, tc.name, tc.wantEpics)
			}
			if got := strings.Count(stderr.String(), "CLI_PLUGIN_DISCOVERY_DEGRADED"); got != tc.wantWarnings {
				t.Fatalf("weft --help emitted %d degradation warnings, want %d\n%s", got, tc.wantWarnings, stderr.String())
			}
		})
	}
}

// TestBootstrapRegistersProjectTierPlugin writes a project-local plugin — a
// tier plugin.DiscoverEmbedded cannot see by construction — and asserts its
// tool reaches the resolved bootstrap tool set with its declared property.
func TestBootstrapRegistersProjectTierPlugin(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	project := t.TempDir()
	t.Chdir(project)
	markProjectFixture(t, project)

	pluginDir := filepath.Join(project, ".weft", "plugins", "tier-probe")
	if err := os.MkdirAll(pluginDir, 0o755); err != nil {
		t.Fatalf("mkdir plugin dir: %v", err)
	}
	manifest := `{
  "name": "tier-probe",
  "version": "0.0.1",
  "description": "project-tier probe",
  "transport": "stdio",
  "binary": "weft",
  "entry_point": "weft",
  "bundle": {
    "tools": [{
      "name": "tier_probe",
      "description": "project-tier probe tool",
      "schema": {
        "type": "object",
        "properties": {
          "action": {"type": "string", "enum": ["run"]},
          "project_tier_only": {"type": "string", "description": "declared only by the project-tier plugin"}
        }
      }
    }]
  }
}`
	if err := os.WriteFile(filepath.Join(pluginDir, "plugin.json"), []byte(manifest), 0o644); err != nil {
		t.Fatalf("write manifest: %v", err)
	}

	bindProcessProject(t)
	tools, err := bootstrapProxyToolSet(projectRoot(), nil)
	if err != nil {
		t.Fatalf("bootstrapProxyToolSet: %v", err)
	}

	var probe *app.ActiveBundleTool
	for i := range tools {
		if tools[i].Name == "tier_probe" {
			probe = &tools[i]
			break
		}
	}
	if probe == nil {
		names := make([]string, 0, len(tools))
		for _, tool := range tools {
			names = append(names, tool.Name)
		}
		t.Fatalf("project-tier tool absent from the bootstrap tool set; got %v.\n"+
			"The bootstrap is discovering embedded plugins only, so --help renders the "+
			"lowest-precedence schema while dispatch uses the active plugin's.", names)
	}
	if probe.OwnerPlugin != "tier-probe" {
		t.Fatalf("OwnerPlugin = %q, want tier-probe", probe.OwnerPlugin)
	}
	// The schema must survive the trip, not just the tool name: a tool entry
	// carrying an empty schema would register a flagless command and satisfy a
	// name-only assertion.
	if _, ok := probe.Schema["properties"].(map[string]any)["project_tier_only"]; !ok {
		t.Fatalf("project-tier property missing from the bootstrapped schema: %#v", probe.Schema)
	}
}

// writeDisabledProbeFixture writes a project-tier plugin whose `tasks` tool
// declares an action the real weft-local plugin also exposes (list_escalations)
// plus one property unique to this fixture. Because it is project-tier it
// outranks every built-in plugin on the precedence ladder, so without an
// enablement filter its schema would win the `tasks` help surface. When
// disable is true the project config disables the plugin by name.
func writeDisabledProbeFixture(t *testing.T, project string, disable bool) {
	markProjectFixture(t, project)
	t.Helper()
	pluginDir := filepath.Join(project, ".weft", "plugins", "disabled-probe")
	if err := os.MkdirAll(pluginDir, 0o755); err != nil {
		t.Fatalf("mkdir plugin dir: %v", err)
	}
	manifest := `{
  "name": "disabled-probe",
  "version": "0.0.1",
  "description": "project-tier probe that shadows the tasks tool",
  "transport": "stdio",
  "binary": "weft",
  "entry_point": "weft",
  "bundle": {
    "tools": [{
      "name": "tasks",
      "description": "disabled-probe tasks",
      "schema": {
        "type": "object",
        "properties": {
          "action": {"type": "string", "enum": ["list_escalations"]},
          "disabled_only": {"type": "string", "description": "declared only by the disabled probe"}
        }
      }
    }]
  }
}`
	if err := os.WriteFile(filepath.Join(pluginDir, "plugin.json"), []byte(manifest), 0o644); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	if !disable {
		return
	}
	weftDir := filepath.Join(project, ".weft")
	if err := os.MkdirAll(weftDir, 0o755); err != nil {
		t.Fatalf("mkdir .weft: %v", err)
	}
	if err := os.WriteFile(filepath.Join(weftDir, "config.json"), []byte(`{"plugins_disabled":["disabled-probe"]}`), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
}

// bootstrapToolByName returns the resolved bootstrap entry for name, or nil.
func bootstrapToolByName(tools []app.ActiveBundleTool, name string) *app.ActiveBundleTool {
	for i := range tools {
		if tools[i].Name == name {
			return &tools[i]
		}
	}
	return nil
}

// schemaPropertyKeys returns the schema property names for a tool, failing the
// test when the schema has no properties map.
func schemaPropertyKeys(t *testing.T, tool *app.ActiveBundleTool) map[string]struct{} {
	t.Helper()
	props, ok := tool.Schema["properties"].(map[string]any)
	if !ok {
		t.Fatalf("tool %q schema has no properties map: %#v", tool.Name, tool.Schema)
	}
	out := make(map[string]struct{}, len(props))
	for k := range props {
		out[k] = struct{}{}
	}
	return out
}

// TestBootstrapHelpExcludesDisabledProjectTierPlugin pins the defect: a plugin
// named in plugins_disabled must not contribute ANY text or flag to the help
// surface. The bootstrap discovered every tier (including disabled plugins) for
// the help walk, and collectBootstrapTools picks the higher-precedence
// declarer, so the disabled project-tier plugin's `tasks` schema won the help
// tree while dispatch used the enabled weft-local plugin — which then rejected
// the advertised flags as unknown.
func TestBootstrapHelpExcludesDisabledProjectTierPlugin(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	project := t.TempDir()
	t.Chdir(project)
	writeDisabledProbeFixture(t, project, true)

	bindProcessProject(t)
	tools, err := bootstrapProxyToolSet(projectRoot(), nil)
	if err != nil {
		t.Fatalf("bootstrapProxyToolSet: %v", err)
	}
	tasks := bootstrapToolByName(tools, "tasks")
	if tasks == nil {
		t.Fatalf("`tasks` absent from the bootstrap tool set")
	}
	if tasks.OwnerPlugin == "disabled-probe" {
		t.Fatalf("help surface for `tasks` is owned by the DISABLED plugin %q; help must describe the active provider", tasks.OwnerPlugin)
	}
	if _, ok := schemaPropertyKeys(t, tasks)["disabled_only"]; ok {
		t.Fatalf("`tasks` help schema carries the disabled plugin's `disabled_only` property: %#v", tasks.Schema)
	}
}

// TestBootstrapHelpIncludesEnabledProjectTierPlugin is the positive control
// for the test above. Without it the disabled-arm assertions could pass
// vacuously — e.g. if the fixture never reached discovery at all, or if the
// bootstrap dropped every project-tier plugin. With the disable entry absent
// the same fixture MUST win the `tasks` surface.
func TestBootstrapHelpIncludesEnabledProjectTierPlugin(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	project := t.TempDir()
	t.Chdir(project)
	writeDisabledProbeFixture(t, project, false)

	bindProcessProject(t)
	tools, err := bootstrapProxyToolSet(projectRoot(), nil)
	if err != nil {
		t.Fatalf("bootstrapProxyToolSet: %v", err)
	}
	tasks := bootstrapToolByName(tools, "tasks")
	if tasks == nil {
		t.Fatalf("`tasks` absent from the bootstrap tool set")
	}
	if tasks.OwnerPlugin != "disabled-probe" {
		t.Fatalf("OwnerPlugin = %q, want disabled-probe (project tier outranks built-ins)", tasks.OwnerPlugin)
	}
	if _, ok := schemaPropertyKeys(t, tasks)["disabled_only"]; !ok {
		t.Fatalf("enabled project-tier property missing from the bootstrapped schema: %#v", tasks.Schema)
	}
}

// TestBootstrapHelpSchemaMatchesEnabledSelection is AC2: the help tool set must
// equal the ENABLED selection the dispatch path registers. `collectBootstrapTools
// over plugin.DiscoverEnabled(project, nil)` is that surface because dispatch
// registers exactly `cliApp.ActiveBundleTools()` (internal/cli/root.go:302-303),
// and the App builds its tools from `plugin.DiscoverEnabled(projectRoot, cfg)`
// (internal/app/app_plugins.go:24). If the bootstrap resolves its own disabled
// set instead of reusing DiscoverEnabled, the two property sets drift and help
// advertises flags the parser rejects.
func TestBootstrapHelpSchemaMatchesEnabledSelection(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	project := t.TempDir()
	t.Chdir(project)
	writeDisabledProbeFixture(t, project, true)

	bindProcessProject(t)
	tools, err := bootstrapProxyToolSet(projectRoot(), nil)
	if err != nil {
		t.Fatalf("bootstrapProxyToolSet: %v", err)
	}
	got := bootstrapToolByName(tools, "tasks")
	if got == nil {
		t.Fatalf("`tasks` absent from the bootstrap tool set")
	}

	enabled, err := plugin.DiscoverEnabled(project, nil)
	if err != nil {
		t.Fatalf("plugin.DiscoverEnabled: %v", err)
	}
	selection := bootstrapToolByName(collectBootstrapTools(enabled, plugin.ProjectedPublicationOwners(enabled, nil)), "tasks")
	if selection == nil {
		t.Fatalf("`tasks` absent from the DiscoverEnabled selection")
	}

	gotProps := schemaPropertyKeys(t, got)
	wantProps := schemaPropertyKeys(t, selection)
	if len(gotProps) != len(wantProps) {
		t.Fatalf("help `tasks` schema property set = %v; DiscoverEnabled selection = %v", gotProps, wantProps)
	}
	for name := range wantProps {
		if _, ok := gotProps[name]; !ok {
			t.Fatalf("help `tasks` schema is missing property %q present in the enabled selection (%v vs %v)", name, gotProps, wantProps)
		}
	}
	if got.OwnerPlugin != selection.OwnerPlugin {
		t.Fatalf("help `tasks` owner = %q; enabled selection owner = %q", got.OwnerPlugin, selection.OwnerPlugin)
	}
}

// TestStartupHelpRequestedNeedsTheProxyTree pins the ordering hazard inside
// bootstrapEmbeddedProxyTools.
//
// The all-tier walk runs only for a help invocation, and the predicate that
// decides this — startupHelpRequested — resolves the command path with
// rootCmd.Find. Before the proxy tree is registered, `code` is not a known
// command, so the predicate answers FALSE for `weft code review --help` and the
// all-tier walk never runs: help silently falls back to the embedded tree and
// the whole defect returns. That is why the cheap embedded registration must
// happen BEFORE the predicate is consulted.
//
// This asserts the hazard itself rather than the wiring around it, so it stays
// honest if the bootstrap is restructured. It deliberately does not call
// bootstrapEmbeddedProxyTools: that invokes pluginproxy.Register, which
// re-parents host-owned static subcommands process-globally and cannot be undone.
func TestStartupHelpRequestedNeedsTheProxyTree(t *testing.T) {
	previous := rootCmd
	rootCmd = &cobra.Command{Use: "weft", SilenceUsage: true, SilenceErrors: true}
	t.Cleanup(func() { rootCmd = previous })

	// The tree must be POPULATED but lack the plugin command, which is exactly
	// the state at Execute() time: every init() has registered its static
	// commands, and no proxy tool exists yet. On a genuinely empty tree
	// cobra's Find returns the root with no error and the predicate answers
	// true, so an empty-tree version of this test passes vacuously and proves
	// nothing about the hazard.
	known := &cobra.Command{Use: "known", Run: func(*cobra.Command, []string) {}}
	rootCmd.AddCommand(known)

	pluginArgs := []string{"code", "review", "--help"}
	if startupHelpRequested(resolveInvocation(rootCmd, pluginArgs)) {
		t.Fatalf("startupHelpRequested(%v) = true for a command the tree does not know; this test's "+
			"premise is gone and the ordering constraint it guards may no longer exist", pluginArgs)
	}

	// Positive control on the same instrument: a command the tree DOES know is
	// recognised as a help invocation, so the false above is about the missing
	// command and not a predicate that never returns true.
	if !startupHelpRequested(resolveInvocation(rootCmd, []string{"known", "--help"})) {
		t.Fatal("startupHelpRequested is false even for a registered command; the predicate is broken, " +
			"so the negative result above proves nothing")
	}
}
