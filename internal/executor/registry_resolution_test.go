package executor

import (
	"errors"
	"os/exec"
	"testing"
	coreexec "wefthq.dev/weft/core/executor"
)

func TestRegistryResolutionUsesFrozenDefaults(t *testing.T) {
	r := NewExecutorRegistry()
	var seen ExecutorConfig
	missing := false
	r.RegisterAdapter("fixture", func(cfg ExecutorConfig) (Executor, error) {
		if missing {
			return nil, &exec.Error{Name: "fixture", Err: exec.ErrNotFound}
		}
		seen = cfg
		return settingsExecutor{}, nil
	})
	if err := r.LoadFromConfig([]ExecutorConfig{{Name: "alias", Adapter: "fixture", Model: "configured", Options: map[string]string{"x": "original"}}}); err != nil {
		t.Fatal(err)
	}
	frozen := r.ExecutionDefaults()
	frozen["alias"].Options["x"] = "stage-value"
	stage, err := coreexec.ResolveExecution(coreexec.TaskLease{RequiredEngine: "alias", Contract: coreexec.TaskContract{ExecutorDefaults: frozen}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.CreateForExecution("alias", *stage); err != nil {
		t.Fatal(err)
	}
	if seen.Options["x"] != "stage-value" {
		t.Fatal("frozen invocation was replaced by registry defaults")
	}
	if _, err := r.Create("alias", "requested"); err != nil {
		t.Fatal(err)
	}
	if seen.Model != "requested" || seen.Options["x"] != "original" || seen.Invocation != nil {
		t.Fatalf("legacy recipe mutated: %+v", seen)
	}
	missing = true
	_, err = r.CreateForExecution("alias", *stage)
	var unavailable *coreexec.EngineUnavailableError
	if !errors.As(err, &unavailable) || !errors.Is(err, exec.ErrNotFound) {
		t.Fatalf("late binary failure lost its type: %v", err)
	}
}
