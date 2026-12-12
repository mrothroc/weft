package cli

import (
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"
	"wefthq.dev/weft/internal/daemon"
)

func assertExecutorSelections(t *testing.T, root string, names []string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, ".weft", "daemon.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]any
	if err := yaml.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"max_concurrent", "dispatch_interval", "notifications", "routing_rules", "worker", "executors", "model", "sandbox"} {
		if _, ok := raw[key]; ok {
			t.Fatalf("HOST_DEFAULT_FROZEN: %s: generated daemon.yaml froze host default %s\n%s", key, key, data)
		}
	}
	if len(raw) != 1 {
		t.Fatalf("expected exactly enabled_executors, got %s", data)
	}
	var selected struct {
		Names []string `yaml:"enabled_executors"`
	}
	if err := yaml.Unmarshal(data, &selected); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(selected.Names, names) {
		t.Fatalf("selections = %v, want %v", selected.Names, names)
	}
	cfg, err := daemon.LoadConfig(root)
	if err != nil {
		t.Fatal(err)
	}
	want := daemon.DefaultConfig()
	if len(cfg.Executors) == 0 {
		t.Fatal("missing inherited executor")
	}
	if !reflect.DeepEqual(cfg.Executors[:1], want.Executors) {
		t.Fatalf("inherited executor changed: %+v", cfg.Executors)
	}
	if len(cfg.Executors) != len(names)+1 {
		t.Fatalf("resolved executors = %+v", cfg.Executors)
	}
	cfg.Executors = want.Executors
	if !reflect.DeepEqual(cfg, want) {
		t.Fatalf("absent settings did not inherit defaults: %+v", cfg)
	}
}

func TestPromptAcceptedExecutorDoesNotFreezeHostDefaults(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	// The written daemon.yaml is present; LoadConfig follows its file branch, not the HOME fallback.
	dir := filepath.Join(root, ".weft")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	detected := []DetectedExecutor{{Name: "codex", Adapter: "codex", Detected: true}}
	if err := promptEnableExecutors(detected, strings.NewReader("y\n"), io.Discard, dir); err != nil {
		t.Fatal(err)
	}
	assertExecutorSelections(t, root, []string{"codex"})
}

func TestInitAcceptedExecutorDoesNotFreezeHostDefaults(t *testing.T) {
	for _, names := range [][]string{{"codex"}, {"pi"}, {"codex", "pi"}} {
		t.Run(strings.Join(names, "+"), func(t *testing.T) {
			root := t.TempDir()
			t.Setenv("HOME", t.TempDir())
			chdirForTest(t, root)
			found := map[string]string{}
			for _, name := range names {
				found[name] = "/test/" + name
			}
			t.Cleanup(stubLookPath(t, found))
			isInteractiveFunc = func(*os.File) bool { return true }
			input, err := os.CreateTemp(t.TempDir(), "input")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = input.Close() })
			if _, err := input.WriteString(strings.Repeat("y\n", len(names))); err != nil {
				t.Fatal(err)
			}
			if _, err := input.Seek(0, 0); err != nil {
				t.Fatal(err)
			}
			old := os.Stdin
			os.Stdin = input
			t.Cleanup(func() { os.Stdin = old })
			cmd := &cobra.Command{}
			out := new(strings.Builder)
			cmd.SetOut(out)
			if err := runInit(cmd, nil); err != nil {
				t.Fatal(err)
			}
			for _, name := range names {
				prompt := "Found " + name + " at " + found[name] + ". Enable as executor? [y/N] "
				if !strings.Contains(out.String(), prompt) {
					t.Errorf("output missing prompt %q: %s", prompt, out)
				}
			}
			// Interactive mode keeps its prompts but still closes with the next
			// CLI command; it never prints the detection JSON.
			if !strings.HasSuffix(out.String(), nextCLIAction) {
				t.Errorf("interactive output must end with %q:\n%s", nextCLIAction, out)
			}
			if strings.Contains(out.String(), "Executor detection results:") {
				t.Errorf("interactive output must not print detection JSON:\n%s", out)
			}
			assertExecutorSelections(t, root, names)
		})
	}
}

func TestAddExecutorDoesNotFreezeHostDefaults(t *testing.T) {
	for _, existing := range []bool{false, true} {
		t.Run(map[bool]string{false: "missing", true: "minimal"}[existing], func(t *testing.T) {
			root := t.TempDir()
			t.Setenv("HOME", t.TempDir())
			chdirForTest(t, root)
			t.Cleanup(stubLookPath(t, map[string]string{"pi": "/test/pi"}))
			if existing {
				dir := filepath.Join(root, ".weft")
				if err := os.MkdirAll(dir, 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "daemon.yaml"), []byte("enabled_executors: [codex]\n"), 0644); err != nil {
					t.Fatal(err)
				}
			}
			cmd := &cobra.Command{}
			cmd.SetOut(io.Discard)
			if err := runAddExecutor(cmd, []string{"pi"}); err != nil {
				t.Fatal(err)
			}
			names := []string{"pi"}
			if existing {
				names = []string{"codex", "pi"}
			}
			assertExecutorSelections(t, root, names)
		})
	}
}

func TestAddExecutorPreservesExplicitValues(t *testing.T) {
	root := t.TempDir()
	chdirForTest(t, root)
	t.Cleanup(stubLookPath(t, map[string]string{"pi": "/test/pi"}))
	dir := filepath.Join(root, ".weft")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "daemon.yaml")
	text := "# chosen settings\nnotifications: {desktop: false}\nunknown: '0012'\nexecutors: [{name: own, adapter: opencode, model: custom, max_concurrent: 1}]\n"
	if err := os.WriteFile(path, []byte(text), 0644); err != nil {
		t.Fatal(err)
	}
	cmd := &cobra.Command{}
	cmd.SetOut(io.Discard)
	if err := runAddExecutor(cmd, []string{"pi"}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{"# chosen settings", "desktop: false", "'0012'", "model: custom"} {
		if !strings.Contains(string(data), part) {
			t.Fatalf("lost %q: %s", part, data)
		}
	}
	cfg, err := daemon.LoadConfig(root)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Notifications.Desktop || len(cfg.Executors) != 2 || cfg.Executors[0].Name != "own" {
		t.Fatalf("config: %+v", cfg)
	}
}

func TestExplicitDaemonConfigSharesSelectionsAndWarning(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "custom.yaml")
	content := "enabled_executors: [codex]\nexecutors: [{name: old, adapter: claude, model: claude-sonnet-4-20250514, max_concurrent: 1}]\n"
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	stderr, err := os.CreateTemp(t.TempDir(), "stderr")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stderr.Close() }()
	old := os.Stderr
	os.Stderr = stderr
	defer func() { os.Stderr = old }()
	cfg, err := loadDaemonConfig(root, path)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Executors) != 2 || cfg.Executors[1].Name != "codex" {
		t.Fatalf("explicit path ignored selection: %+v", cfg)
	}
	data, err := os.ReadFile(stderr.Name())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "DAEMON_RETIRED_MODEL") {
		t.Fatalf("RETIRED_MODEL_WARNING_MISSING: %s", data)
	}
}
