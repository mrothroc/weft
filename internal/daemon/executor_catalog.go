package daemon

import (
	"maps"
	"slices"
	"time"

	coreexecutor "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/builtins"
)

// resolvedExecutorCatalog keeps registration and frozen defaults on one winner
// set. Declared names load strictly; only optional, undeclared built-ins skip.
type resolvedExecutorCatalog struct {
	configs  []executor.ExecutorConfig
	defaults coreexecutor.ExecutionSettingsSnapshot
	declared map[string]bool
	builtin  map[string]bool
}

func (c *Config) executorCatalog() resolvedExecutorCatalog {
	winners := map[string]executor.ExecutorConfig{}
	overrides := map[string]*time.Duration{}
	var daemonDefault time.Duration
	declared := map[string]bool{}
	builtin := map[string]bool{}
	for _, cfg := range builtins.DefaultExecutorConfigs() {
		winners[cfg.Name] = cfg
		builtin[cfg.Name] = true
	}
	if c != nil {
		daemonDefault = c.ExecutionTimeout
		for _, definition := range c.Executors {
			overrides[definition.Name] = nil
			if definition.ExecutionTimeout != nil {
				value := *definition.ExecutionTimeout
				overrides[definition.Name] = &value
			}
			adapter := definition.Adapter
			if adapter == "" {
				adapter = definition.Name
			}
			var envAllowlist []string
			if definition.EnvAllowlist != nil {
				envAllowlist = append([]string{}, (*definition.EnvAllowlist)...)
			}
			winners[definition.Name] = executor.ExecutorConfig{Name: definition.Name, Adapter: adapter,
				BinaryPath: definition.BinaryPath, Model: definition.Model, Options: maps.Clone(definition.Options), Sandbox: definition.Sandbox,
				WorkDir: definition.WorkDir, MaxConcurrent: definition.MaxConcurrent, EnvAllowlist: envAllowlist}
			declared[definition.Name] = true
		}
	}
	result := resolvedExecutorCatalog{declared: declared, builtin: builtin, defaults: coreexecutor.ExecutionSettingsSnapshot{}}
	for _, name := range slices.Sorted(maps.Keys(winners)) {
		cfg := winners[name]
		cfg.ExecutionTimeout, _ = coreexecutor.ResolveExecutionTimeout(nil, nil, overrides[name], daemonDefault)
		result.configs = append(result.configs, cfg)
		result.defaults[name] = coreexecutor.ExecutorDefaults{Adapter: cfg.Adapter, Model: cfg.Model,
			Options: maps.Clone(cfg.Options), Sandbox: cfg.Sandbox, WorkDir: cfg.WorkDir, ExecutionTimeout: overrides[name]}
	}
	return result
}

// ExecutorConfigs projects the built-in and configured engine catalogue.
func (c *Config) ExecutorConfigs() []executor.ExecutorConfig { return c.executorCatalog().configs }

// ExecutorInventory identifies the historical population for automatic work.
type ExecutorInventory int

const (
	AppInventory ExecutorInventory = iota
	WorkerInventory
)

// LoadExecutorCatalog is the shared registration policy for both placements.
// Factories must already be registered for the caller's execution surface.
// On error the caller must discard the partially constructed registry.
func (c *Config) LoadExecutorCatalog(registry *executor.ExecutorRegistry, mode ExecutorInventory) error {
	catalog := c.executorCatalog()
	required := map[string]bool{}
	for _, cfg := range builtins.DefaultRequiredExecutorConfigs() {
		required[cfg.Name] = true
	}
	for _, cfg := range catalog.configs {
		if catalog.declared[cfg.Name] || (mode == AppInventory && required[cfg.Name]) {
			if err := registry.LoadFromConfig([]executor.ExecutorConfig{cfg}); err != nil {
				source := ""
				if catalog.declared[cfg.Name] {
					source = "resolved daemon configuration"
				}
				return &coreexecutor.EngineUnavailableError{Engine: cfg.Name, Adapter: cfg.Adapter,
					Source: source, Cause: err}
			}
			continue
		}
		registry.LoadFromConfigBestEffort([]executor.ExecutorConfig{cfg})
	}
	var inventory []string
	for _, name := range registry.RegisteredNames() {
		if mode == AppInventory && catalog.builtin[name] || mode == WorkerInventory && catalog.declared[name] {
			inventory = append(inventory, name)
		}
	}
	return registry.SetInventoryNames(inventory)
}
