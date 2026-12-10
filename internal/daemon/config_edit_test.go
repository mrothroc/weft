package daemon

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestEnableExecutorsPreservesExplicitConfig(t *testing.T) {
	content := `# operator header
max_concurrent: 0 # intentional zero
notifications: {desktop: false} # disabled
default_executor: "" # explicit empty
executors:
  - name: codex
    adapter: stdio
    model: custom-model
    max_concurrent: 2
    sandbox: intentional
extension:
  quoted: '0012' # spelling matters
  unknown: &value {answer: 42}
  reference: *value
`
	path := writeDaemonFixture(t, t.TempDir(), content)
	added, err := EnableExecutors(path, []string{"codex", "opencode"})
	if err != nil {
		t.Fatal(err)
	}
	if len(added) != 1 || added[0].Name != "opencode" {
		t.Fatalf("added: %+v", added)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var before, after map[string]any
	if err := yaml.Unmarshal([]byte(content), &before); err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal(data, &after); err != nil {
		t.Fatal(err)
	}
	delete(after, "enabled_executors")
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("explicit values clobbered:\n%s", data)
	}
	for _, text := range []string{"# operator header", "# intentional zero", "# disabled", "# explicit empty", "'0012'", "# spelling matters", "&value", "*value"} {
		if !strings.Contains(string(data), text) {
			t.Errorf("lost %q:\n%s", text, data)
		}
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0640 {
		t.Fatalf("permissions: %o", info.Mode().Perm())
	}
	added, err = EnableExecutors(path, []string{"codex", "opencode"})
	if err != nil || len(added) != 0 {
		t.Fatalf("duplicate: %+v %v", added, err)
	}
	again, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	info2, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(again) != string(data) || !info.ModTime().Equal(info2.ModTime()) {
		t.Fatal("duplicate rewrote file")
	}
	cfg, err := LoadConfigFile(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Executors) != 2 || cfg.Executors[0].Model != "custom-model" || cfg.Notifications.Desktop || cfg.MaxConcurrent != 0 {
		t.Fatalf("effective config changed: %+v", cfg)
	}
}

func TestEnableExecutorsRefusesUnsafeEdits(t *testing.T) {
	for name, content := range map[string]string{
		"malformed":          "enabled_executors: [",
		"duplicate":          "notifications: {}\nnotifications: {}\n",
		"multiple documents": "{}\n---\n{}\n",
		"root merge":         "base: &base {notifications: {desktop: false}}\n<<: *base\n",
		"sequence alias":     "selection: &selection [codex]\nenabled_executors: *selection\n",
		"item alias":         "choice: &choice codex\nenabled_executors: [*choice]\n",
		"anchored selection": "enabled_executors: &selection [codex]\nextension: *selection\n",
		"root sequence":      "[]\n",
		"unknown preset":     "enabled_executors: [unknown]\n",
	} {
		t.Run(name, func(t *testing.T) {
			path := writeDaemonFixture(t, t.TempDir(), content)
			if _, err := EnableExecutors(path, []string{"pi"}); err == nil {
				t.Fatal("unsafe edit accepted")
			}
			data, err := os.ReadFile(path)
			if err != nil || string(data) != content {
				t.Fatal("refusal changed file")
			}
		})
	}
	root := t.TempDir()
	target := writeDaemonFixture(t, root, "notifications: {desktop: false}\n")
	link := filepath.Join(root, "link.yaml")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if _, err := EnableExecutors(link, []string{"codex"}); err == nil {
		t.Fatal("symlink accepted")
	}
	if _, err := EnableExecutors(root, []string{"codex"}); err == nil {
		t.Fatal("directory accepted")
	}
	if _, err := EnableExecutors(target, []string{"unknown"}); err == nil {
		t.Fatal("unknown selection accepted")
	}
	// A regular file used as a parent must fail without modifying that file.
	if _, err := EnableExecutors(filepath.Join(target, "daemon.yaml"), []string{"codex"}); err == nil {
		t.Fatal("invalid parent accepted")
	}
	data, err := os.ReadFile(target)
	if err != nil || string(data) != "notifications: {desktop: false}\n" {
		t.Fatal("target changed")
	}
}

func TestEnableExecutorsEmptyAndLegacyDocuments(t *testing.T) {
	legacy, err := yaml.Marshal(DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{"empty": "", "comment": "# retain me\n", "null selections": "enabled_executors: null # selected later\n", "scalar only": "notifications: {desktop: false}\n", "legacy": string(legacy)} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			path := writeDaemonFixture(t, root, content)
			if _, err := EnableExecutors(path, []string{"codex", "codex"}); err != nil {
				t.Fatal(err)
			}
			cfg, err := LoadConfig(root)
			if err != nil {
				t.Fatal(err)
			}
			if len(cfg.Executors) != 2 || cfg.Executors[1].Sandbox != "workspace-write" {
				t.Fatalf("config: %+v", cfg)
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if name == "comment" && !strings.Contains(string(data), "# retain me") {
				t.Fatal("lost comment")
			}
		})
	}
	path := filepath.Join(t.TempDir(), ".weft", "daemon.yaml")
	if _, err := EnableExecutors(path, []string{"codex"}); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0644 {
		t.Fatalf("new permissions: %o", info.Mode().Perm())
	}
}

func TestEnableExecutorsIOFailuresPreserveFile(t *testing.T) {
	path := writeDaemonFixture(t, t.TempDir(), "notifications: {desktop: false}\n")
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0000); err != nil {
		t.Fatal(err)
	}
	_, readErr := EnableExecutors(path, []string{"codex"})
	if err := os.Chmod(path, 0640); err != nil {
		t.Fatal(err)
	}
	if readErr == nil {
		t.Fatal("unreadable config accepted")
	}
	dir := filepath.Dir(path)
	if err := os.Chmod(dir, 0500); err != nil {
		t.Fatal(err)
	}
	_, writeErr := EnableExecutors(path, []string{"codex"})
	if err := os.Chmod(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if writeErr == nil {
		t.Fatal("unwritable directory accepted")
	}
	actual, err := os.ReadFile(path)
	if err != nil || string(actual) != string(original) {
		t.Fatal("failed write changed file")
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("temporary files leaked: %v %v", entries, err)
	}
}

// TestEnableExecutorDefinitionWritesBinaryPath proves the explicit-definition
// writer records binary_path, preserves unrelated nodes and is idempotent by
// name. This is the daemon half of `weft init add-executor --adapter --binary`.
func TestEnableExecutorDefinitionWritesBinaryPath(t *testing.T) {
	root := t.TempDir()
	path := writeDaemonFixture(t, root, "# operator header\nnotifications: {desktop: false} # disabled\n")
	binary := filepath.Join(t.TempDir(), "pig")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	def := ExecutorDefinition{Name: "pig", Adapter: "pi", BinaryPath: binary, MaxConcurrent: 1}

	added, err := EnableExecutorDefinition(path, def)
	if err != nil {
		t.Fatal(err)
	}
	if len(added) != 1 || added[0].Name != "pig" {
		t.Fatalf("added: %+v", added)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"# operator header", "# disabled", "name: pig", "adapter: pi", "binary_path: " + binary} {
		if !strings.Contains(string(data), want) {
			t.Errorf("written config lost %q:\n%s", want, data)
		}
	}

	added, err = EnableExecutorDefinition(path, def)
	if err != nil || len(added) != 0 {
		t.Fatalf("duplicate: %+v %v", added, err)
	}
}

// configuredExecutor returns the resolved definition for name or fails.
func configuredExecutor(t *testing.T, cfg *Config, name string) ExecutorDefinition {
	t.Helper()
	for _, ex := range cfg.Executors {
		if ex.Name == name {
			return ex
		}
	}
	t.Fatalf("executor %q not configured: %+v", name, cfg.Executors)
	return ExecutorDefinition{}
}

// TestEnableExecutorDefinitionWritesWhenOnlyPresetNamesIt is the preset
// regression: enabled_executors resolves codex into the parsed Config, but the
// file's literal executors sequence does not define it. An explicit
// definition with a binary_path must still be written, because "explicit
// definitions win by name" compares against explicit entries only.
func TestEnableExecutorDefinitionWritesWhenOnlyPresetNamesIt(t *testing.T) {
	root := t.TempDir()
	path := writeDaemonFixture(t, root, "enabled_executors: [codex]\n")
	binary := filepath.Join(t.TempDir(), "codex")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	def := ExecutorDefinition{Name: "codex", Adapter: "codex", BinaryPath: binary, MaxConcurrent: 1}

	added, err := EnableExecutorDefinition(path, def)
	if err != nil {
		t.Fatal(err)
	}
	if len(added) != 1 || added[0].Name != "codex" {
		t.Fatalf("explicit definition suppressed by preset: added=%+v", added)
	}
	cfg, err := LoadConfigFile(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := configuredExecutor(t, cfg, "codex"); got.BinaryPath != binary {
		t.Fatalf("resolved codex binary_path = %q, want %q", got.BinaryPath, binary)
	}
}

// TestEnableExecutorDefinitionWritesWhenOnlyDefaultNamesIt is the default
// regression: with no executors key the parsed Config carries the implicit
// default claude host executor, which must not suppress an explicit claude
// definition carrying a binary_path.
func TestEnableExecutorDefinitionWritesWhenOnlyDefaultNamesIt(t *testing.T) {
	root := t.TempDir()
	path := writeDaemonFixture(t, root, "notifications: {desktop: false}\n")
	binary := filepath.Join(t.TempDir(), "claude")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	def := ExecutorDefinition{Name: "claude", Adapter: "claude", BinaryPath: binary, MaxConcurrent: 1}

	added, err := EnableExecutorDefinition(path, def)
	if err != nil {
		t.Fatal(err)
	}
	if len(added) != 1 || added[0].Name != "claude" {
		t.Fatalf("explicit definition suppressed by default: added=%+v", added)
	}
	cfg, err := LoadConfigFile(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := configuredExecutor(t, cfg, "claude"); got.BinaryPath != binary {
		t.Fatalf("resolved claude binary_path = %q, want %q", got.BinaryPath, binary)
	}
}

// TestEnableExecutorDefinitionDoesNotOverwriteExplicitEntry pins the
// no-overwrite half: an explicit executors entry with the same name is
// authoritative, so the writer leaves the file bytes untouched.
func TestEnableExecutorDefinitionDoesNotOverwriteExplicitEntry(t *testing.T) {
	root := t.TempDir()
	content := "executors:\n  - name: pig\n    adapter: pi\n"
	path := writeDaemonFixture(t, root, content)
	binary := filepath.Join(t.TempDir(), "pig")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	def := ExecutorDefinition{Name: "pig", Adapter: "pi", BinaryPath: binary, MaxConcurrent: 1}

	added, err := EnableExecutorDefinition(path, def)
	if err != nil {
		t.Fatal(err)
	}
	if len(added) != 0 {
		t.Fatalf("explicit entry was overwritten: added=%+v", added)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != content {
		t.Fatalf("file bytes changed:\n%s", data)
	}
}
