package cli

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/testutil/runtimeenv"
)

func protocolOnlyWritePlugin(t *testing.T, root, name, body string) string {
	t.Helper()
	dir := filepath.Join(root, ".weft", "plugins", name)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	header := fmt.Sprintf("name: %s\nversion: 1.0.0\ntransport: stdio\nbinary: unused\n", name)
	if err := os.WriteFile(filepath.Join(dir, "plugin.yaml"), []byte(header+body), 0600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func protocolOnlySupersedeLocal(t *testing.T, root string) {
	t.Helper()
	inventory, err := plugin.DiscoverEmbedded()
	if err != nil {
		t.Fatal(err)
	}
	for _, dp := range inventory {
		if dp.Manifest.Name != "weft-local" {
			continue
		}
		if dp.Manifest.Components.Get("git_host") == nil {
			t.Fatal("fixture requires the local Git binding")
		}
		var body strings.Builder
		body.WriteString("components:\n")
		for _, name := range dp.Manifest.Components.EnabledNames() {
			if name != "git_host" {
				fmt.Fprintf(&body, "  %s: {enabled: true}\n", name)
			}
		}
		protocolOnlyWritePlugin(t, root, "higher-provider", body.String())
		return
	}
	t.Fatal("missing weft-local")
}

func TestProtocolOnlyBootstrapHelp(t *testing.T) {
	for _, name := range []string{"ordinary", "git-only", "degraded-config", "degraded-discovery"} {
		t.Run(name, func(t *testing.T) {
			root := canonicalTempDir(t)
			markProjectFixture(t, root)
			switch name {
			case "git-only":
				protocolOnlySupersedeLocal(t, root)
			case "degraded-config":
				disabledWriteConfig(t, root, `{"plugins_disabled":`)
			case "degraded-discovery":
				for _, dir := range []string{"duplicate-one", "duplicate-two"} {
					p := protocolOnlyWritePlugin(t, root, dir, "components: {work: {enabled: true}}\n")
					data, err := os.ReadFile(filepath.Join(p, "plugin.yaml"))
					if err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(p, "plugin.yaml"), bytes.Replace(data, []byte(dir), []byte("duplicate"), 1), 0600); err != nil { //nolint:gosec // G703: p is a plugin directory inside this test's fixture root.
						t.Fatal(err)
					}
				}
			}
			t.Setenv("HOME", t.TempDir())
			t.Setenv("WEFT_PROJECT_ROOT", root)
			t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
			t.Setenv("WEFT_LOG_LEVEL", "warn")
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			cmd := exec.CommandContext(t.Context(), exe, "-test.run=^TestDisabledPluginCLIChild$", "--", "--disabled-policy-cli", "--help")
			cmd.Dir = root
			cmd.Env = runtimeenv.WorkerEnv(os.Environ())
			output, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("root help: %v\n%s", err, output)
			}
			showsLocal := bytes.Contains(output, []byte("  epics "))
			if showsLocal != (name == "ordinary") {
				t.Fatalf("protocol_only CLI help local epics = %t\n%s", showsLocal, output)
			}
			if strings.HasPrefix(name, "degraded-") && !bytes.Contains(output, []byte("CLI_PLUGIN_DISCOVERY_DEGRADED")) {
				t.Fatalf("expected discovery fallback:\n%s", output)
			}
		})
	}
}

func TestProtocolOnlyProjectRefusalDefinitions(t *testing.T) {
	root := canonicalTempDir(t)
	t.Setenv("HOME", t.TempDir())
	protocolOnlyWritePlugin(t, root, "restricted", "components: {special: {enabled: true, protocol_only: true}}\nbundle:\n  tools:\n    - {name: hidden-tool, schema: {type: object}}\n")
	protocolOnlyWritePlugin(t, root, "ordinary", "components: {other: {enabled: true}}\nbundle:\n  tools:\n    - {name: regular-tool, schema: {type: object}}\n")
	location := projectLocation{rejectedPluginRoot: root, guidance: pluginProjectGuidance}
	var names []string
	for _, tool := range location.rejectedTools() {
		names = append(names, tool.definition.Name)
	}
	if !slices.Equal(names, []string{"regular-tool"}) {
		t.Fatalf("protocol_only refusal set = %v", names)
	}
}

func TestProtocolOnlyInstallSkills(t *testing.T) {
	root := canonicalTempDir(t)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	markProjectFixture(t, root)
	collect := func() ([]string, func(string, string) ([]byte, error)) {
		t.Helper()
		merged, read, err := aggregateInstallAssets(root)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, skill := range merged.Skills {
			names = append(names, skill.SourcePlugin+"/"+skill.SourceID)
		}
		slices.Sort(names)
		return names, read
	}
	before, _ := collect()
	want := slices.DeleteFunc(slices.Clone(before), func(name string) bool {
		return strings.HasPrefix(name, "weft-local/")
	})
	if len(want) == len(before) || len(want) == 0 {
		t.Fatalf("skill fixture needs local and asset-only skills: %v", before)
	}
	protocolOnlySupersedeLocal(t, root)
	after, read := collect()
	if !slices.Equal(after, want) {
		t.Errorf("protocol_only install skill set = %v, want %v", after, want)
	}
	if _, err := read("weft-local", "plugin.yaml"); err == nil {
		t.Error("protocol_only install registered a file reader for the withdrawn owner")
	}
}

func TestProtocolOnlyGenerateSkill(t *testing.T) {
	root := canonicalTempDir(t)
	t.Setenv("HOME", t.TempDir())
	t.Chdir(root)
	markProjectFixture(t, root)
	bindProcessProject(t)
	for _, name := range []string{"restricted", "ordinary"} {
		marker := ""
		if name == "restricted" {
			marker = ", protocol_only: true"
		}
		dir := protocolOnlyWritePlugin(t, root, name, fmt.Sprintf("components: {%s: {enabled: true%s}}\n", name, marker))
		fragment := fmt.Sprintf("---\nname: %s\ndescription: fixture\n---\n\n# %s skill body\n", name, name)
		if err := os.WriteFile(filepath.Join(dir, "skill.md"), []byte(fragment), 0600); err != nil {
			t.Fatal(err)
		}
	}
	assertComposition := func() {
		t.Helper()
		content, err := generateSkill("claude")
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(content, "<!-- Active plugins: core, ordinary -->") ||
			strings.Contains(content, "restricted skill body") || !strings.Contains(content, "ordinary skill body") {
			t.Fatalf("protocol_only generated skill has wrong fragments:\n%s", content)
		}
	}
	assertComposition()
	protocolOnlyWritePlugin(t, root, "broken", "components: []\n")
	assertComposition()
}

func TestProtocolOnlyInstallWithdrawsManagedSkills(t *testing.T) {
	root := canonicalTempDir(t)
	markProjectFixture(t, root)
	t.Chdir(root)
	_, _, cleanup := withInstallTestEnv(t)
	t.Cleanup(cleanup)

	sync := func() {
		t.Helper()
		if err := execCmd(t, "install", "--client", "claude-code", "--scope", "project"); err != nil {
			t.Fatal(err)
		}
	}
	sync()
	indexPath := filepath.Join(root, ".claude", ".weft-managed-index.json")
	before := readInstallManagedIndex(t, indexPath)
	localFile := filepath.Join(root, ".claude", "skills", "weft-sdlc-workflow", "SKILL.md")
	assertPathExists(t, localFile)
	if !managedIndexHasSource(before, "weft-local", "weft-sdlc-workflow") {
		t.Fatal("managed index did not record local skill")
	}

	protocolOnlySupersedeLocal(t, root)
	sync()
	after := readInstallManagedIndex(t, indexPath)
	if _, err := os.Stat(localFile); !os.IsNotExist(err) ||
		managedIndexHasSource(after, "weft-local", "weft-sdlc-workflow") ||
		!managedIndexHasSource(after, "weft-sdlc", "plan-structure") {
		t.Fatalf("protocol_only install retained a managed local skill or lost a coexistence skill: %v", err)
	}
}
