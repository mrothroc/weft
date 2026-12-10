package executor

import (
	"errors"
	"maps"
	"os/exec"
	coreexecutor "wefthq.dev/weft/core/executor"
)

func engineFactoryError(name, adapter string, err error) error {
	var missing *exec.Error
	if errors.As(err, &missing) {
		return &coreexecutor.EngineUnavailableError{Engine: name, Adapter: adapter, Cause: err}
	}
	return err
}

// ExecutionDefaults returns detached settings for loaded executor bindings.
func (r *ExecutorRegistry) ExecutionDefaults() coreexecutor.ExecutionSettingsSnapshot {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.executionDefaultsLocked()
}

func (r *ExecutorRegistry) executionDefaultsLocked() coreexecutor.ExecutionSettingsSnapshot {
	defaults := coreexecutor.ExecutionSettingsSnapshot{}
	for name, entry := range r.executors {
		cfg := entry.config
		defaults[name] = coreexecutor.ExecutorDefaults{Adapter: cfg.Adapter, Model: cfg.Model,
			Options: maps.Clone(cfg.Options), Sandbox: cfg.Sandbox, WorkDir: cfg.WorkDir}
	}
	return defaults
}

func (r *ExecutorRegistry) resolveExecutionLocked(name, model string) (*coreexecutor.StageExecution, error) {
	return coreexecutor.ResolveExecution(coreexecutor.TaskLease{RequiredEngine: name,
		Contract: coreexecutor.TaskContract{Model: model, ExecutorDefaults: r.executionDefaultsLocked()}}, nil)
}
