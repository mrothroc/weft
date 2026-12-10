package dispatch

import (
	"errors"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	iexecutor "wefthq.dev/weft/internal/executor"
)

// TestRegistryEngineRefusalNamesAdapter proves an --executor value that matches
// no registered executor is refused with the registered executor names and their
// adapters. An adapter name given as the executor ("pi") is therefore refused
// with the executor that actually carries it ("pig (adapter pi)").
func TestRegistryEngineRefusalNamesAdapter(t *testing.T) {
	registry := iexecutor.NewExecutorRegistry()
	registry.RegisterAdapter("pi", func(iexecutor.ExecutorConfig) (iexecutor.Executor, error) { return reviewEngine{}, nil })
	if err := registry.LoadFromConfig([]iexecutor.ExecutorConfig{{Name: "pig", Adapter: "pi", MaxConcurrent: 1}}); err != nil {
		t.Fatal(err)
	}

	_, err := ResolveRegistryEngine(registry, "pi", "")
	var unavailable *executor.EngineUnavailableError
	if !errors.As(err, &unavailable) {
		t.Fatalf("adapter-as-executor not refused typed: %v", err)
	}
	if !strings.Contains(err.Error(), `unknown local executor "pi"`) || !strings.Contains(err.Error(), "pig (adapter pi)") {
		t.Fatalf("refusal did not name the executor and its adapter: %v", err)
	}
	if got, err := ResolveRegistryEngine(registry, "pig", ""); err != nil || got != "pig" {
		t.Fatalf("registered executor=%q err=%v", got, err)
	}
}
