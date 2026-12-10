package daemon

import (
	"fmt"
	"io"
	"os"

	"gopkg.in/yaml.v3"

	"wefthq.dev/weft/internal/executor"
)

// configSelections is file metadata, never part of the resolved Config snapshot.
type configSelections struct {
	WorkspacePolicy yaml.Node `yaml:"workspace_policy"`
	Enabled         []string  `yaml:"enabled_executors"`
	Executors       []struct {
		Adapter      string `yaml:"adapter"`
		Model        string `yaml:"model"`
		Name         string `yaml:"name"`
		Acknowledged string `yaml:"retired_model_acknowledged"`
	} `yaml:"executors"`
}

// ExecutorPreset returns the current settings for an opt-in built-in executor.
// Persist the selected name, not these settings: defaults must remain live.
//
// Only adapters the shipped host actually registers are presets (see
// executor.IsRegisteredAdapter); offering a preset whose adapter has no factory
// would write a daemon.yaml that silently drops the executor at load.
func ExecutorPreset(name string) (ExecutorDefinition, bool) {
	if !executor.IsRegisteredAdapter(name) {
		return ExecutorDefinition{}, false
	}
	switch name {
	case "codex":
		return ExecutorDefinition{Name: name, Adapter: name, MaxConcurrent: 1, Sandbox: "workspace-write"}, true
	default:
		// A registered adapter with no curated preset still gets a usable
		// definition: same recipe shape, adapter named after the executor.
		return ExecutorDefinition{Name: name, Adapter: name, MaxConcurrent: 1}, true
	}
}

// LoadConfigFile reads an explicit daemon config path without global fallback.
// A nil diagnostics writer means os.Stderr, independent of the CLI log level.
// Each load reports unacknowledged known retired models; it never edits the file.
func LoadConfigFile(path string, diagnostics io.Writer) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading daemon config %q: %w", path, err)
	}
	return loadConfigData(path, data, diagnostics)
}

func loadConfigData(path string, data []byte, diagnostics io.Writer) (*Config, error) {
	cfg, selections, err := parseConfigData(data)
	if err != nil {
		return nil, fmt.Errorf("parsing daemon config %q: %w", path, err)
	}
	if diagnostics == nil {
		diagnostics = os.Stderr
	}
	warnRetiredModels(diagnostics, path, selections)
	return cfg, nil
}

func parseConfigData(data []byte) (*Config, configSelections, error) {
	var selections configSelections
	if err := validateConfigKeys(data); err != nil {
		return nil, selections, err
	}
	if err := yaml.Unmarshal(data, &selections); err != nil {
		return nil, selections, err
	}
	if node := selections.WorkspacePolicy; node.Kind != 0 {
		if node.Kind != yaml.ScalarNode || node.Tag != "!!str" {
			return nil, selections, fmt.Errorf("workspace_policy must be a string")
		}
		if err := ValidateWorkspacePolicy(node.Value); err != nil {
			return nil, selections, err
		}
	}
	cfg := DefaultConfig()
	if err := yaml.Unmarshal(data, cfg); err != nil {
		return nil, selections, err
	}
	for _, name := range selections.Enabled {
		def, ok := ExecutorPreset(name)
		if !ok {
			return nil, selections, fmt.Errorf("enabled_executors: unknown preset %q (supported: %s)", name, executor.SupportedAdaptersHint())
		}
		if !hasExecutor(cfg, name) {
			cfg.Executors = append(cfg.Executors, def)
		}
	}
	if err := cfg.validateExecutorBinaryPaths(); err != nil {
		return nil, selections, err
	}
	return cfg, selections, nil
}

func hasExecutor(cfg *Config, name string) bool {
	for _, ex := range cfg.Executors {
		if ex.Name == name {
			return true
		}
	}
	return false
}

// hasExplicitExecutor reports whether the file's literal executors sequence
// declares name. It deliberately ignores the implicit default host executor and
// enabled_executors presets, which only exist in the resolved Config.
func hasExplicitExecutor(selections configSelections, name string) bool {
	for _, ex := range selections.Executors {
		if ex.Name == name {
			return true
		}
	}
	return false
}

// This detects only a known retired former default, not arbitrary dated models
// or live provider availability. Equal values cannot establish file authorship.
func warnRetiredModels(out io.Writer, path string, selections configSelections) {
	for _, ex := range selections.Executors {
		if ex.Adapter != "claude" || ex.Model != "claude-sonnet-4-20250514" || ex.Acknowledged == ex.Model {
			continue
		}
		_, _ = fmt.Fprintf(out, "WARNING DAEMON_RETIRED_MODEL: %q executor %q model %q matches a retired former host default; it may be a legacy generated value. Configuration left unchanged. Change this model to the supported family alias sonnet, or review custom settings before replacing an uncustomized file with enabled_executors selections. To retain this pin deliberately, set retired_model_acknowledged to %q on this executor.\n", path, ex.Name, ex.Model, ex.Model)
	}
}
