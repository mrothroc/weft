package app

import (
	"testing"
	"wefthq.dev/weft/internal/executor"
)

func mustExecutorRegistry(t *testing.T) *executor.ExecutorRegistry {
	t.Helper()
	r, err := buildExecutorRegistry(nil)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func journalFixtureRegistry(t *testing.T) *executor.ExecutorRegistry {
	t.Helper()
	r := executor.NewExecutorRegistry()
	r.RegisterAdapter("test", func(executor.ExecutorConfig) (executor.Executor, error) { return nil, nil })
	if err := r.LoadFromConfig([]executor.ExecutorConfig{{Name: "engine", Adapter: "test"}}); err != nil {
		t.Fatal(err)
	}
	return r
}
