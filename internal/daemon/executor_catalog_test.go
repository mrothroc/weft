package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	coreexec "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/builtins"
	"wefthq.dev/weft/internal/executor/executortest"
)

func TestExecutorCatalogUnionAndPrecedence(t *testing.T) {
	cfg := &Config{Executors: []ExecutorDefinition{{Name: "codex", Adapter: "pi", Model: "fixture:high", Options: map[string]string{"x": "y"}}, {Name: "alias", Adapter: "pi"}}}
	configs := cfg.ExecutorConfigs()
	snapshot := cfg.ExecutionDefaults()
	for _, name := range builtins.DefaultEngineNames() {
		if _, ok := snapshot[name]; !ok {
			t.Fatalf("missing builtin %s", name)
		}
	}
	if snapshot["codex"].Adapter != "pi" || snapshot["codex"].Model != "fixture:high" || snapshot["alias"].Adapter != "pi" {
		t.Fatal(snapshot)
	}
	for _, entry := range configs {
		defaults := snapshot[entry.Name]
		if defaults.Adapter != entry.Adapter || defaults.Model != entry.Model || !reflect.DeepEqual(defaults.Options, entry.Options) {
			t.Fatal("projections disagree")
		}
		if entry.Name == "codex" && (entry.Sandbox != "" || entry.MaxConcurrent != 0) {
			t.Fatal("shadow inherited builtin fields")
		}
	}
	snapshot["codex"].Options["x"] = "changed"
	if cfg.Executors[0].Options["x"] != "y" || cfg.ExecutionDefaults()["codex"].Options["x"] != "y" {
		t.Fatal("snapshot aliases config")
	}
	if len(cfg.Executors) != 2 {
		t.Fatal("operator selections expanded")
	}
}

func TestExecutorCatalogUnavailableShadowDoesNotFallback(t *testing.T) {
	boom := errors.New("fixture binary absent")
	for _, declared := range []bool{false, true} {
		cfg := &Config{}
		if declared {
			cfg.Executors = []ExecutorDefinition{{Name: "codex", Adapter: "pi"}}
		}
		r := executor.NewExecutorRegistry()
		for _, name := range builtins.DefaultEngineNames() {
			r.RegisterAdapter(name, func(executor.ExecutorConfig) (executor.Executor, error) { return nil, nil })
		}
		r.RegisterAdapter("pi", func(executor.ExecutorConfig) (executor.Executor, error) { return nil, boom })
		err := cfg.LoadExecutorCatalog(r, AppInventory)
		if !declared && err != nil {
			t.Fatalf("optional binary blocks initialization: %v", err)
		}
		if declared {
			var typed *coreexec.EngineUnavailableError
			if !errors.As(err, &typed) || !errors.Is(err, boom) || typed.Engine != "codex" || !strings.Contains(err.Error(), "no fallback") {
				t.Fatalf("hidden broken override: %v", err)
			}
			if _, err := r.Get("codex"); err == nil {
				t.Fatal("shadowed builtin was restored")
			}
		}
	}
}

func TestExecutorCatalogTimeoutProjections(t *testing.T) {
	override := time.Hour
	cfg := &Config{ExecutionTimeout: 30 * time.Minute, Executors: []ExecutorDefinition{
		{Name: "custom", Adapter: "pi", ExecutionTimeout: &override},
		{Name: "alias", Adapter: "pi"},
		{Name: "codex", Adapter: "pi"},
	}}
	defaults := cfg.ExecutionDefaults()
	for _, entry := range cfg.ExecutorConfigs() {
		frozen := defaults[entry.Name].ExecutionTimeout
		want := cfg.ExecutionTimeout
		if entry.Name == "custom" {
			want = override
			if frozen == nil || frozen == &override || *frozen != want {
				t.Fatalf("authored override not detached: %v", frozen)
			}
		} else if frozen != nil {
			t.Fatalf("%s: absence became an override: %v", entry.Name, frozen)
		}
		if entry.ExecutionTimeout != want || cfg.ExecutorExecutionTimeout(entry.Name) != want {
			t.Errorf("%s: effective config=%s helper=%s want=%s", entry.Name, entry.ExecutionTimeout, cfg.ExecutorExecutionTimeout(entry.Name), want)
		}
	}
	if cfg.ExecutorExecutionTimeout("unknown") != cfg.ExecutionTimeout {
		t.Error("unknown name lost daemon fallback")
	}
	override = time.Second
	if defaults["custom"].ExecutionTimeout == nil || *defaults["custom"].ExecutionTimeout != time.Hour {
		t.Fatal("snapshot aliases authored timeout")
	}
	detached := cfg.ExecutionDefaults()
	*detached["custom"].ExecutionTimeout = time.Minute
	if override != time.Second {
		t.Fatal("snapshot mutation changed config")
	}
}

// Exercise real factories and process launches, with a decoy default so a
// dropped override fails by observation without ever invoking an installed CLI.
func TestExecutorCatalogBinarySelection(t *testing.T) {
	for _, surface := range []builtins.Surface{builtins.SurfaceInProcess, builtins.SurfaceWorker} {
		for _, adapter := range executor.BuiltinAdapterNames {
			for _, declared := range []bool{true, false} {
				t.Run(fmt.Sprintf("surface%d/%s/declared%t", surface, adapter, declared), func(t *testing.T) {
					root := t.TempDir()
					observed := filepath.Join(root, "observed")
					script := "#!/bin/sh\nprintf '%s' \"$0\" > '" + observed + "'\n"
					fallback := filepath.Join(root, adapter)
					executortest.WriteFakeEngine(t, fallback, script)
					t.Setenv("PATH", root+string(os.PathListSeparator)+os.Getenv("PATH"))
					definitions := "executors:\n"
					wants := map[string]string{}
					for _, name := range []string{"first", "second"} {
						definitions += fmt.Sprintf("  - name: %s\n    adapter: %s\n    max_concurrent: 1\n", name, adapter)
						wants[name] = fallback
						if declared {
							binary := filepath.Join(root, name)
							executortest.WriteFakeEngine(t, binary, script)
							definitions += fmt.Sprintf("    binary_path: %q\n", binary)
							wants[name] = binary
						}
					}
					cfg, err := LoadConfigFile(writeDaemonFixture(t, root, definitions), nil)
					if err != nil {
						t.Fatal(err)
					}
					registry := executor.NewExecutorRegistry()
					var lookups []string
					builtins.Register(registry, builtins.Options{Surface: surface, LookPath: func(name string) (string, error) {
						lookups = append(lookups, name)
						return exec.LookPath(name)
					}})
					// Load just the two declared entries; optional builtins need no probes.
					for _, entry := range cfg.ExecutorConfigs() {
						if _, ok := wants[entry.Name]; !ok {
							continue
						}
						if !declared && entry.BinaryPath != "" {
							t.Fatalf("absence changed projection: %+v", entry)
						}
						if err := registry.LoadFromConfig([]executor.ExecutorConfig{entry}); err != nil {
							t.Fatal(err)
						}
					}
					for _, name := range []string{"first", "second"} {
						engine, err := registry.Get(name)
						if err != nil {
							t.Fatal(err)
						}
						ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
						defer cancel()
						events, err := engine.Execute(ctx, root, &executor.Quest{Task: executor.TaskIdentity{ID: "fixture", Title: "fixture"}})
						if err != nil {
							t.Fatal(err)
						}
						for range events {
						}
						got, err := os.ReadFile(observed)
						if err != nil {
							t.Fatal(err)
						}
						if string(got) != wants[name] {
							t.Errorf("%s ran %q, want %q", name, got, wants[name])
						}
						if err := os.Remove(observed); err != nil {
							t.Fatal(err)
						}
					}
					if !declared {
						var want []string
						if adapter != "claude" {
							want = []string{adapter, adapter}
						}
						if !reflect.DeepEqual(lookups, want) {
							t.Errorf("default lookup = %v, want %v", lookups, want)
						}
					}
				})
			}
		}
	}
}
