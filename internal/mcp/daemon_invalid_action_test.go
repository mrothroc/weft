package mcp

import (
	"context"
	"testing"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/plugin"
)

func TestDaemonRejectsRemovedActionBeforeExecutorConstruction(t *testing.T) {
	registry := executor.NewExecutorRegistry()
	mock := func(executor.ExecutorConfig) (executor.Executor, error) { return executor.NewMockExecutor(), nil }
	registry.RegisterAdapter("fixture", mock)
	if err := registry.LoadFromConfig([]executor.ExecutorConfig{{Name: "fixture", Adapter: "fixture"}}); err != nil {
		t.Fatal(err)
	}
	constructions := 0
	registry.RegisterAdapter("fixture", func(cfg executor.ExecutorConfig) (executor.Executor, error) {
		constructions++
		return mock(cfg)
	})
	check := func(t *testing.T, handle func(context.Context, gomcp.CallToolRequest) (*gomcp.CallToolResult, error)) {
		t.Helper()
		req := callToolRequest("daemon", "run")
		req.Params.Arguments["executor"] = "fixture"
		req.Params.Arguments["model"] = "fixture-model"
		req.Params.Arguments["prompt"] = "fixture prompt"
		req.Params.Arguments["root"] = t.TempDir()
		result, err := handle(t.Context(), req)
		if err != nil || result == nil || !result.IsError {
			t.Fatalf("expected tool error, got %v, %v", result, err)
		}
		if message, _ := resultText(result); message != `unknown action: "run"` {
			t.Errorf("action rejection = %q, want unknown action", message)
		}
		if constructions != 0 {
			t.Errorf("executor constructions = %d, want zero", constructions)
		}
	}
	for _, absent := range []bool{false, true} {
		tool := NewDaemonToolWithDeps(registry, DaemonToolDeps{
			ValidateBindings: func(string) error {
				t.Error("invalid action consulted bindings")
				return nil
			},
		})
		if absent {
			tool.SetNoProjectStore(&plugin.ProtocolError{Message: "no project store"})
		}
		check(t, tool.Handle)
		check(t, wrapToolHandlerWithActionCapabilityGate(tool, tool.Handle, nil))
	}
	if _, err := registry.Create("fixture", "fixture-model"); err != nil || constructions != 1 {
		t.Fatalf("positive control constructions = %d, error = %v", constructions, err)
	}
}
