package executor

import (
	"context"
	"strings"
	"testing"
	coreexecutor "wefthq.dev/weft/core/executor"
)

type settingsExecutor struct{}

func (settingsExecutor) Execute(context.Context, string, *Quest) (<-chan Event, error) {
	ch := make(chan Event)
	close(ch)
	return ch, nil
}
func TestExecutionSettingsPrecedenceAndIsolation(t *testing.T) {
	r := NewExecutorRegistry()
	var got ExecutorConfig
	r.RegisterAdapter("fixture", func(c ExecutorConfig) (Executor, error) { got = c; return settingsExecutor{}, nil })
	if err := r.LoadFromConfig([]ExecutorConfig{{Name: "opaque", Adapter: "fixture", Model: "default", Options: map[string]string{"effort": "low"}}}); err != nil {
		t.Fatal(err)
	}
	stage := coreexecutor.StageExecution{Engine: "opaque", Adapter: "fixture", Model: "override", Options: map[string]string{"effort": "medium"}}
	if _, err := r.CreateForExecution("opaque", stage); err != nil {
		t.Fatal(err)
	}
	stage.Options["effort"] = "high"
	if got.Model != "override" || got.Options["effort"] != "medium" || got.Invocation == nil {
		t.Fatal(got)
	}
	stage.Adapter = "different"
	if _, err := r.CreateForExecution("opaque", stage); err == nil {
		t.Fatal("registered adapter mismatch accepted")
	}
	if _, err := r.Create("opaque", ""); err != nil {
		t.Fatal(err)
	}
	if got.Model != "default" || got.Options["effort"] != "low" || got.Invocation != nil {
		t.Fatal("legacy config mutated", got)
	}
}

func TestRegistryExecutionOptionsIsolation(t *testing.T) {
	registry := NewExecutorRegistry()
	var seen []string
	registry.RegisterAdapter("capture", func(cfg ExecutorConfig) (Executor, error) {
		seen = append(seen, cfg.Options["effort"])
		cfg.Options["effort"] = "factory mutation"
		return &capturingFactoryExecutor{}, nil
	})
	options := map[string]string{"effort": "high"}
	if err := registry.LoadFromConfig([]ExecutorConfig{{Name: "native", Adapter: "capture", Options: options}}); err != nil {
		t.Fatal(err)
	}
	options["effort"] = "caller mutation"
	if _, err := registry.Create("native", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Create("native", ""); err != nil {
		t.Fatal(err)
	}
	for _, value := range seen {
		if value != "high" {
			t.Fatalf("configuration leaked between factory invocations: %v", seen)
		}
	}
}

func TestExecutionSettingsUnsupportedBuiltinOptions(t *testing.T) {
	for _, adapter := range append(append([]string(nil), BuiltinAdapterNames...), "stdio") {
		if adapter == "codex" || adapter == "pi" {
			continue
		}
		t.Run(adapter, func(t *testing.T) {
			registry := NewExecutorRegistry()
			calls := 0
			registry.RegisterAdapter(adapter, func(ExecutorConfig) (Executor, error) { calls++; return settingsExecutor{}, nil })
			if err := registry.LoadFromConfig([]ExecutorConfig{{Name: "opaque", Adapter: adapter}}); err != nil {
				t.Fatal(err)
			}
			stage := coreexecutor.StageExecution{Engine: "opaque", Adapter: adapter, Options: map[string]string{"effort": "high"}}
			if _, err := registry.CreateForExecution("opaque", stage); err == nil {
				t.Fatal("unsupported options silently accepted")
			}
			if calls != 1 {
				t.Fatal("unsupported option reached factory")
			}
		})
	}
}

func TestPiInvocationOptionsRefusedBeforeFactory(t *testing.T) {
	for _, options := range []map[string]string{nil, {}, {"effort": "high"}, {"unknown": "value"}} {
		registry := NewExecutorRegistry()
		calls := 0
		registry.RegisterAdapter("pi", func(ExecutorConfig) (Executor, error) { calls++; return settingsExecutor{}, nil })
		if err := registry.LoadFromConfig([]ExecutorConfig{{Name: "native", Adapter: "pi"}}); err != nil {
			t.Fatal(err)
		}
		_, err := registry.CreateForExecution("native", coreexecutor.StageExecution{Engine: "native", Adapter: "pi", Model: "model:high", Options: options})
		if len(options) == 0 {
			if err != nil || calls != 2 {
				t.Fatalf("model-only invocation refused: %v calls=%d", err, calls)
			}
		} else if err == nil || !strings.Contains(err.Error(), "does not support invocation options") || calls != 1 {
			t.Errorf("pi options reached factory: options=%v err=%v calls=%d", options, err, calls)
		}
	}
}
