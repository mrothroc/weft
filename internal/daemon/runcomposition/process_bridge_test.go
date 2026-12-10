package runcomposition

import (
	"context"
	"errors"
	"testing"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	iexecutor "wefthq.dev/weft/internal/executor"
)

type processStartFailure struct{ cause error }

func (e processStartFailure) Execute(context.Context, string, *iexecutor.Quest) (<-chan iexecutor.Event, error) {
	return nil, e.cause
}

func TestProcessObservationSynchronousBridge(t *testing.T) {
	raw := &execproc.ProcessObservationError{Reason: "PROCESS_DRAIN_UNCONFIRMED", Err: context.Canceled}
	for _, proof := range []error{raw, executor.ProcessObservationFailure(raw)} {
		registry := iexecutor.NewExecutorRegistry()
		registry.RegisterAdapter("fixture", func(iexecutor.ExecutorConfig) (iexecutor.Executor, error) { return processStartFailure{proof}, nil })
		if err := registry.LoadFromConfig([]iexecutor.ExecutorConfig{{Name: "fixture", Adapter: "fixture"}}); err != nil {
			t.Fatal(err)
		}
		engine, err := EngineFactoryFromRegistry(registry)("fixture")
		if err != nil {
			t.Fatal(err)
		}
		_, err = engine.Execute(t.Context(), executor.TaskLease{TaskSpec: []byte(`{"task":{"id":"item"}}`)}, &executor.Workspace{RootDir: t.TempDir()})
		var failure *executor.ExecutionFailureError
		if !errors.Is(err, raw) || !errors.As(err, &failure) || failure.Reason != raw.Reason {
			t.Errorf("synchronous bridge erased typed cause: %v", err)
		}
	}
}
