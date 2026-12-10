package daemon

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	coreexecutor "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/executor/executortest"
)

func writeDaemonFixture(t *testing.T, root, content string) string {
	t.Helper()
	path := filepath.Join(root, ".weft", "daemon.yaml")
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0640); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestConfigSelections(t *testing.T) {
	cases := []struct {
		name, yaml string
		names      []string
		desktop    bool
		invalid    bool
	}{
		{"empty", "", []string{"claude"}, true, false},
		{"presets", "enabled_executors: [codex, opencode, codex]\n", []string{"claude", "codex", "opencode"}, true, false},
		{"null", "enabled_executors: null\n", []string{"claude"}, true, false},
		{"empty selections", "enabled_executors: []\n", []string{"claude"}, true, false},
		{"replace", "executors: [{name: codex, adapter: codex, max_concurrent: 1}]\n", []string{"codex"}, true, false},
		{"empty replace", "executors: []\n", []string{}, true, true},
		{"append explicit", "executors: [{name: custom, adapter: opencode, max_concurrent: 1}]\nenabled_executors: [codex]\n", []string{"custom", "codex"}, true, false},
		{"empty notifications", "notifications: {}\n", []string{"claude"}, true, false},
		{"notifications true", "notifications: {desktop: true}\n", []string{"claude"}, true, false},
		{"notifications false", "notifications: {desktop: false}\n", []string{"claude"}, false, false},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			writeDaemonFixture(t, root, tt.yaml)
			cfg, err := LoadConfig(root)
			if err != nil {
				t.Fatal(err)
			}
			names := make([]string, 0, len(cfg.Executors))
			for _, ex := range cfg.Executors {
				names = append(names, ex.Name)
			}
			if !reflect.DeepEqual(names, tt.names) || cfg.Notifications.Desktop != tt.desktop {
				t.Fatalf("config: %+v", cfg)
			}
			if (cfg.Validate() != nil) != tt.invalid {
				t.Fatalf("validation = %v", cfg.Validate())
			}
		})
	}
}

func TestConfigPresetErrorsAndExplicitWins(t *testing.T) {
	for _, content := range []string{"enabled_executors: [unknown]", "enabled_executors: ['']", "enabled_executors: codex", "enabled_executors: {}", "enabled_executors: [codex]\nenabled_executors: [pi]", "enabled_executors: [gemini]"} {
		if _, _, err := parseConfigData([]byte(content)); err == nil {
			t.Errorf("accepted %q", content)
		}
	}
	cfg, _, err := parseConfigData([]byte("executors: [{name: codex, adapter: opencode, model: custom, max_concurrent: 2, sandbox: intentional}]\nenabled_executors: [codex, pi]"))
	if err != nil {
		t.Fatal(err)
	}
	want := ExecutorDefinition{Name: "codex", Adapter: "opencode", Model: "custom", MaxConcurrent: 2, Sandbox: "intentional"}
	if !reflect.DeepEqual(cfg.Executors[0], want) || len(cfg.Executors) != 2 {
		t.Fatalf("explicit entry overwritten: %+v", cfg.Executors)
	}
	cfg, _, err = parseConfigData([]byte("executors: [{name: codex, adapter: codex}]\nenabled_executors: [codex]"))
	if err != nil || cfg.Executors[0].MaxConcurrent != 0 || cfg.Executors[0].Sandbox != "" {
		t.Fatalf("explicit omissions filled: %+v %v", cfg, err)
	}
}

func TestConfigGlobalExecutorsOnlyWithoutFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.MkdirAll(filepath.Join(home, ".weft"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".weft", "config.json"), []byte(`{"daemon.executors":[{"name":"global","adapter":"stdio","max_concurrent":1}]}`), 0644); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	cfg, err := LoadConfig(root)
	if err != nil || !hasExecutor(cfg, "global") {
		t.Fatalf("missing global: %+v %v", cfg, err)
	}
	for _, content := range []string{"", "enabled_executors: [codex]", "notifications: {desktop: false}"} {
		writeDaemonFixture(t, root, content)
		cfg, err = LoadConfig(root)
		if err != nil || hasExecutor(cfg, "global") {
			t.Fatalf("file imported global: %+v %v", cfg, err)
		}
	}
}

func TestConfigRetiredModelWarning(t *testing.T) {
	const retired = "claude-sonnet-4-20250514"
	cases := []struct {
		adapter, model, ack string
		warn                bool
	}{
		{"claude", retired, "", true}, {"claude", retired, retired, false},
		{"claude", retired, "another", true}, {"claude", "sonnet", "", false},
		{"claude", "claude-sonnet-4-20250515", "", false}, {"claude", "custom", "", false},
		{"codex", retired, "", false},
	}
	for _, tt := range cases {
		t.Run(tt.adapter+"/"+tt.model+"/"+tt.ack, func(t *testing.T) {
			text := fmt.Sprintf("executors:\n  - name: chosen\n    adapter: %s\n    model: %s\n    max_concurrent: 1\n    retired_model_acknowledged: %q\n", tt.adapter, tt.model, tt.ack)
			path := writeDaemonFixture(t, t.TempDir(), text)
			var out bytes.Buffer
			cfg, err := LoadConfigFile(path, &out)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(out.String(), "DAEMON_RETIRED_MODEL") != tt.warn {
				t.Fatalf("warning = %q", out.String())
			}
			if cfg.Executors[0].Model != tt.model {
				t.Fatal("model modified")
			}
			data, err := os.ReadFile(path)
			if err != nil || string(data) != text {
				t.Fatal("file modified")
			}
			if tt.warn {
				for _, value := range []string{path, "chosen", retired, "sonnet", "left unchanged"} {
					if !strings.Contains(out.String(), value) {
						t.Errorf("missing %q: %s", value, &out)
					}
				}
			}
		})
	}
}

func TestLoadConfigRetiredWarningWiring(t *testing.T) {
	root := t.TempDir()
	text := "executors:\n  - name: chosen\n    adapter: claude\n    model: claude-sonnet-4-20250514\n    max_concurrent: 1\n"
	path := writeDaemonFixture(t, root, text)
	errFile, err := os.CreateTemp(t.TempDir(), "stderr")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = errFile.Close() }()
	old := os.Stderr
	os.Stderr = errFile
	defer func() { os.Stderr = old }()
	for i := 0; i < 2; i++ {
		if _, err := LoadConfig(root); err != nil {
			t.Fatal(err)
		}
	}
	data, err := os.ReadFile(errFile.Name())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(data), "DAEMON_RETIRED_MODEL") != 2 {
		t.Fatalf("RETIRED_MODEL_WARNING_MISSING: %s", data)
	}
	acknowledged := text + "    retired_model_acknowledged: claude-sonnet-4-20250514\n"
	writeDaemonFixture(t, root, acknowledged)
	if _, err := LoadConfig(root); err != nil {
		t.Fatal(err)
	}
	writeDaemonFixture(t, root, text)
	if _, err := LoadConfig(root); err != nil {
		t.Fatal(err)
	}
	data, err = os.ReadFile(errFile.Name())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(data), "DAEMON_RETIRED_MODEL") != 3 {
		t.Fatalf("acknowledgment/removal warning count: %s", data)
	}
	actual, err := os.ReadFile(path)
	if err != nil || string(actual) != text {
		t.Fatal("loader changed file")
	}
}

func TestRetiredAcknowledgementIsPerEntry(t *testing.T) {
	content := "executors:\n- {name: first, adapter: claude, model: claude-sonnet-4-20250514, retired_model_acknowledged: claude-sonnet-4-20250514}\n- {name: second, adapter: claude, model: claude-sonnet-4-20250514}\n"
	var out bytes.Buffer
	_, err := LoadConfigFile(writeDaemonFixture(t, t.TempDir(), content), &out)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(out.String(), "DAEMON_RETIRED_MODEL") != 1 || !strings.Contains(out.String(), `executor "second"`) {
		t.Fatal(out.String())
	}
}

// An optional fixture lets the evidence run exercise the real LoadConfig on an
// operator-visible file without starting a scheduler or any executor processes.
func TestLoadConfigLegacyFileEvidence(t *testing.T) {
	root := os.Getenv("WEFT_LEGACY_CONFIG_FIXTURE")
	if root == "" {
		t.Skip("no external fixture requested")
	}
	cfg, err := LoadConfig(root)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Executors[0].Model != "claude-sonnet-4-20250514" {
		t.Fatal("model not preserved")
	}
}

func TestConfigWarningEscapesFields(t *testing.T) {
	content := "executors: [{name: \"line\\nnext\", adapter: claude, model: claude-sonnet-4-20250514}]"
	var out bytes.Buffer
	_, err := loadConfigData("path\nnext", []byte(content), &out)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(out.String(), "\n") != 1 {
		t.Fatal("unescaped diagnostic", out.String())
	}
	_, err = LoadConfigFile(filepath.Join(t.TempDir(), "missing"), io.Discard)
	if err == nil {
		t.Fatal("explicit missing file accepted")
	}
}

func TestSelectionFileInheritsCurrentDefaults(t *testing.T) {
	// The same bytes are used before and after the saved-byte default mutation.
	content := "enabled_executors: [codex]\n"
	root := t.TempDir()
	writeDaemonFixture(t, root, content)
	cfg, err := LoadConfig(root)
	if err != nil {
		t.Fatal(err)
	}
	defaults := DefaultConfig()
	if cfg.MaxConcurrent != defaults.MaxConcurrent || cfg.Notifications != defaults.Notifications || !reflect.DeepEqual(cfg.Executors[0], defaults.Executors[0]) {
		t.Fatalf("selection file froze host defaults: %+v", cfg)
	}
	t.Logf("unchanged YAML %q resolved max_concurrent=%d desktop=%t model=%q", content, cfg.MaxConcurrent, cfg.Notifications.Desktop, cfg.Executors[0].Model)
}

func TestConfigBinaryPathValidation(t *testing.T) {
	root := t.TempDir()
	binary := filepath.Join(root, "engine")
	executortest.WriteFakeEngine(t, binary, "#!/bin/sh\nexit 0\n")
	nonexec := filepath.Join(root, "not-executable")
	if err := os.WriteFile(nonexec, []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	broken := filepath.Join(root, "broken")
	loop := filepath.Join(root, "loop")
	for path, target := range map[string]string{link: binary, broken: filepath.Join(root, "absent"), loop: loop} {
		if err := os.Symlink(target, path); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name, path, reason string
		missing            bool
	}{
		{"omitted", "", "", false},
		{"executable", binary, "", false},
		{"symlink", link, "", false},
		{"relative", "./engine", "absolute", false},
		{"PATH name", "engine", "absolute", false},
		{"unclean parent", root + "/sub/../engine", "clean", false},
		{"unclean dot", root + "/./engine", "clean", false},
		{"unclean separators", root + "//engine", "clean", false},
		{"trailing separator", binary + "/", "clean", false},
		{"missing", filepath.Join(root, "missing"), "", true},
		{"not executable", nonexec, "executable bit", false},
		{"directory", root, "regular file", false},
		{"broken symlink", broken, "", true},
		{"symlink loop", loop, "", false},
		{"nul", root + "/bad\x00path", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			valid := tc.name == "omitted" || tc.name == "executable" || tc.name == "symlink"
			content := fmt.Sprintf("executors: [{name: custom, adapter: pi, max_concurrent: 1, binary_path: %q}]\n", tc.path)
			project := t.TempDir()
			path := writeDaemonFixture(t, project, content)
			for _, load := range []struct {
				name string
				run  func() (*Config, error)
			}{
				{"project", func() (*Config, error) { return LoadConfig(project) }},
				{"explicit", func() (*Config, error) { return LoadConfigFile(path, io.Discard) }},
				{"validate", func() (*Config, error) {
					cfg := DefaultConfig()
					cfg.Executors = []ExecutorDefinition{{Name: "custom", Adapter: "pi", MaxConcurrent: 1, BinaryPath: tc.path}}
					return cfg, cfg.Validate()
				}},
			} {
				t.Run(load.name, func(t *testing.T) {
					cfg, err := load.run()
					if valid {
						if err != nil {
							t.Fatal(err)
						}
						if cfg.Executors[0].BinaryPath != tc.path {
							t.Fatalf("declared path rewritten: %+v", cfg.Executors[0])
						}
						return
					}
					var typed *coreexecutor.EngineUnavailableError
					if !errors.As(err, &typed) || typed.ReasonCode() != coreexecutor.StageEngineUnavailable || typed.Engine != "custom" || typed.Adapter != "pi" || typed.Source != "resolved daemon configuration" || typed.Cause == nil {
						t.Fatalf("missing typed refusal: %v", err)
					}
					if !strings.Contains(err.Error(), "binary_path") || !strings.Contains(err.Error(), tc.reason) {
						t.Fatalf("wrong cause: %v", err)
					}
					if tc.missing && !errors.Is(err, os.ErrNotExist) {
						t.Fatalf("lost OS cause: %v", err)
					}
				})
			}
		})
	}
}

func TestConfigBinaryPathFallbackPrecedence(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.MkdirAll(filepath.Join(home, ".weft"), 0o700); err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(home, "engine")
	executortest.WriteFakeEngine(t, binary, "#!/bin/sh\nexit 0\n")
	global := filepath.Join(home, ".weft", "config.json")
	writeGlobal := func(path string) {
		t.Helper()
		data, err := json.Marshal(map[string]any{"daemon.executors": []ExecutorDefinition{
			{Name: "custom", Adapter: "pi", BinaryPath: path, MaxConcurrent: 1},
			{Name: "claude", Adapter: "claude", BinaryPath: path, MaxConcurrent: 1},
		}})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(global, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	root := t.TempDir()
	writeGlobal(binary)
	cfg, err := LoadConfig(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Executors) != 2 || cfg.Executors[0].BinaryPath != "" || cfg.Executors[1].BinaryPath != binary {
		t.Fatalf("fallback changed: %+v", cfg.Executors)
	}
	writeGlobal("relative")
	_, err = LoadConfig(root)
	var typed *coreexecutor.EngineUnavailableError
	if !errors.As(err, &typed) || typed.Engine != "custom" {
		t.Fatalf("fallback bypassed validation: %v", err)
	}
	// A project file excludes the user fallback, and presets cannot fill a
	// declared entry's omitted path, even when their names coincide.
	writeDaemonFixture(t, root, "executors: [{name: pi, adapter: pi, max_concurrent: 1}]\nenabled_executors: [pi]\n")
	cfg, err = LoadConfig(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Executors) != 1 || cfg.Executors[0].BinaryPath != "" {
		t.Fatalf("project inherited binary: %+v", cfg.Executors)
	}
}
