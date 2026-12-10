// Package daemon provides configuration and runtime support for the weft daemon,
// which orchestrates concurrent task execution across multiple executor backends.
package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	coreexecutor "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/engineenv"
)

// daemonConfigFile is the name of the daemon config file within the .weft directory.
const daemonConfigFile = "daemon.yaml"

// WorkspacePolicy controls how the daemon provisions workspaces for tasks.
type WorkspacePolicy = string

const (
	// WorkspacePolicyShared means all tasks share the same working directory.
	WorkspacePolicyShared WorkspacePolicy = "shared"

	// WorkspacePolicyWorktree means each task gets its own git worktree.
	WorkspacePolicyWorktree WorkspacePolicy = "worktree"

	// WorkspacePolicyDedicated means a single task runs at a time in the
	// project root. Requires max_concurrent == 1.
	WorkspacePolicyDedicated WorkspacePolicy = "dedicated"
)

// Config holds top-level daemon settings including global concurrency,
// timing parameters, and executor definitions.
type Config struct {
	MaxConcurrent    int                  `yaml:"max_concurrent"`
	DispatchInterval time.Duration        `yaml:"dispatch_interval"`
	SessionTimeout   time.Duration        `yaml:"session_timeout"`
	DrainTimeout     time.Duration        `yaml:"drain_timeout"`
	Executors        []ExecutorDefinition `yaml:"executors"`
	DefaultExecutor  string               `yaml:"default_executor,omitempty"`
	WorkspacePolicy  string               `yaml:"workspace_policy"`
	RoutingRules     RoutingRulesConfig   `yaml:"routing_rules"`
	Notifications    NotificationConfig   `yaml:"notifications"`

	// ExecutionTimeout caps one worker engine execution. The run contract
	// carries the selected executor's timeout; session_timeout does not replace it.
	// Default: 30m.
	ExecutionTimeout time.Duration `yaml:"execution_timeout"`

	// Worker holds configuration for a worker (`weft worker start`).
	Worker WorkerConfig `yaml:"worker"`
}

// WorkerConfig holds settings specific to worker mode.
type WorkerConfig struct {
	// PollInterval is the base interval between lease polls. Default: 5s.
	PollInterval time.Duration `yaml:"poll_interval"`
	// BackoffMax is the maximum backoff duration when no tasks are available. Default: 30s.
	BackoffMax time.Duration `yaml:"backoff_max"`
	// AllowCrossDirectory permits enqueue requests to target workers in a
	// different project root than the current MCP session. Default: true.
	// Set to false to restrict enqueue to the local project root only.
	AllowCrossDirectory *bool `yaml:"allow_cross_directory,omitempty"`
	// SkipPermissions auto-approves all tool permission prompts for agentic
	// executors (e.g. opencode --dangerously-skip-permissions). Default: false
	// for local workers, true for cloud (containerized) workers.
	SkipPermissions *bool `yaml:"skip_permissions,omitempty"`
}

// NotificationConfig controls optional external notifications emitted by the
// daemon's task lifecycle subscribers.
type NotificationConfig struct {
	Desktop bool `yaml:"desktop"`
}

// SkipPermissionsEnabled returns whether permission prompts should be
// auto-approved. Defaults to false (safe for local workers).
func (w WorkerConfig) SkipPermissionsEnabled() bool {
	if w.SkipPermissions == nil {
		return false
	}
	return *w.SkipPermissions
}

// CrossDirectoryAllowed returns whether cross-directory enqueue is permitted.
// Defaults to true if not explicitly set.
func (w WorkerConfig) CrossDirectoryAllowed() bool {
	if w.AllowCrossDirectory == nil {
		return true
	}
	return *w.AllowCrossDirectory
}

// RoutingRulesConfig controls the thresholds for mapping task complexity scores
// to executor cost tiers. Configurable in daemon.yaml under routing_rules.
type RoutingRulesConfig struct {
	HighComplexityThreshold   int `yaml:"high_complexity_threshold"`
	MediumComplexityThreshold int `yaml:"medium_complexity_threshold"`
}

// ExecutorDefinition describes a named executor backend that the daemon can
// dispatch tasks to. Adapter selects which executor implementation to use
// (one of executor.BuiltinAdapterNames, e.g. "claude", "codex").
type ExecutorDefinition struct {
	EnvAllowlist     *[]string         `yaml:"env_allowlist,omitempty" json:"env_allowlist,omitempty"`
	ExecutionTimeout *time.Duration    `yaml:"execution_timeout,omitempty" json:"execution_timeout,omitempty"`
	Options          map[string]string `yaml:"options,omitempty" json:"options,omitempty"`
	Name             string            `yaml:"name" json:"name"`
	Adapter          string            `yaml:"adapter" json:"adapter"`
	Model            string            `yaml:"model,omitempty" json:"model,omitempty"`
	BinaryPath       string            `yaml:"binary_path,omitempty" json:"binary_path,omitempty"`
	MaxConcurrent    int               `yaml:"max_concurrent" json:"max_concurrent"`
	Sandbox          string            `yaml:"sandbox,omitempty" json:"sandbox,omitempty"`
	WorkDir          string            `yaml:"work_dir,omitempty" json:"work_dir,omitempty"`
}

// DefaultConfig returns a Config with sensible defaults suitable for most
// single-machine setups.
func DefaultConfig() *Config {
	return &Config{
		MaxConcurrent:    3,
		WorkspacePolicy:  WorkspacePolicyShared,
		DispatchInterval: 10 * time.Second,
		SessionTimeout:   30 * time.Minute,
		ExecutionTimeout: 30 * time.Minute,
		DrainTimeout:     60 * time.Second,
		Executors: []ExecutorDefinition{
			{
				Name:    "claude",
				Adapter: "claude",
				// An UNDATED family alias, deliberately. This value is resolved at
				// runtime by the operator's claude CLI against the provider's live
				// catalog, not at build time by this repo, so a dated snapshot
				// (e.g. claude-sonnet-4-20250514) or a generation number rots into a
				// provider rejection with no offline detector. "sonnet" is also the
				// idiom already used by this repo's claude fixtures
				// (internal/executor/claude/cli_test.go, internal/executor/registry_test.go).
				Model:         "sonnet",
				MaxConcurrent: 2,
			},
		},
		RoutingRules: RoutingRulesConfig{
			HighComplexityThreshold:   7,
			MediumComplexityThreshold: 4,
		},
		Notifications: NotificationConfig{
			Desktop: true,
		},
		Worker: WorkerConfig{
			PollInterval: 5 * time.Second,
			BackoffMax:   30 * time.Second,
		},
	}
}

// LoadConfig reads daemon configuration from <projectRoot>/.weft/daemon.yaml.
// If the file does not exist, it falls back to the global user config at
// ~/.weft/config.json (key "daemon.executors"), then to DefaultConfig().
// Fields not present in the YAML are filled with default values.
func LoadConfig(projectRoot string) (*Config, error) {
	path := filepath.Join(projectRoot, ".weft", daemonConfigFile)
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			cfg := DefaultConfig()
			if err := mergeGlobalExecutors(cfg); err != nil {
				return nil, err
			}
			if err := cfg.validateExecutorBinaryPaths(); err != nil {
				return nil, err
			}
			if err := ValidateWorkspacePolicy(cfg.WorkspacePolicy); err != nil {
				return nil, err
			}
			return cfg, nil
		}
		return nil, fmt.Errorf("reading daemon config: %w", err)
	}

	return loadConfigData(path, data, nil)
}

// mergeGlobalExecutors reads executor definitions from ~/.weft/config.json
// (key "daemon.executors") and merges them into the config. This lets users
// define executors once globally instead of per-project.
//
// Example ~/.weft/config.json:
//
//	{
//	  "daemon.executors": [
//	    {"name": "claude", "adapter": "claude", "max_concurrent": 2},
//	    {"name": "codex", "adapter": "codex", "max_concurrent": 1}
//	  ]
//	}
func mergeGlobalExecutors(cfg *Config) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil
	}
	data, err := os.ReadFile(filepath.Join(home, ".weft", "config.json"))
	if err != nil {
		return nil
	}

	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil
	}

	execData, ok := raw["daemon.executors"]
	if !ok {
		return nil
	}

	var globalExecs []ExecutorDefinition
	if err := json.Unmarshal(execData, &globalExecs); err != nil {
		var invalid *executorEnvAllowlistError
		if errors.As(err, &invalid) {
			return fmt.Errorf("daemon.executors: %w", err)
		}
		return nil
	}

	// Merge: add global executors that aren't already defined in the config.
	existing := make(map[string]bool, len(cfg.Executors))
	for _, ex := range cfg.Executors {
		existing[ex.Name] = true
	}
	for _, ex := range globalExecs {
		if !existing[ex.Name] {
			if ex.MaxConcurrent <= 0 {
				ex.MaxConcurrent = 1
			}
			cfg.Executors = append(cfg.Executors, ex)
		}
	}
	return nil
}

// Validate checks that the Config is well-formed and returns an error describing
// the first problem found.
func (c *Config) Validate() error {
	if c.MaxConcurrent <= 0 {
		return fmt.Errorf("max_concurrent must be > 0, got %d", c.MaxConcurrent)
	}
	if c.DispatchInterval <= 0 {
		return fmt.Errorf("dispatch_interval must be > 0, got %v", c.DispatchInterval)
	}
	if c.SessionTimeout <= 0 {
		return fmt.Errorf("session_timeout must be > 0, got %v", c.SessionTimeout)
	}
	if c.ExecutionTimeout <= 0 {
		return fmt.Errorf("execution_timeout must be > 0, got %v", c.ExecutionTimeout)
	}
	if c.DrainTimeout <= 0 {
		return fmt.Errorf("drain_timeout must be > 0, got %v", c.DrainTimeout)
	}
	if len(c.Executors) == 0 {
		return errors.New("at least one executor definition is required")
	}

	seen := make(map[string]bool, len(c.Executors))
	for i, ex := range c.Executors {
		if ex.EnvAllowlist != nil {
			if err := engineenv.ValidateAllowlist(*ex.EnvAllowlist); err != nil {
				return fmt.Errorf("executor[%d] %q: %w", i, ex.Name, err)
			}
		}
		if ex.ExecutionTimeout != nil && *ex.ExecutionTimeout <= 0 {
			return fmt.Errorf("executor[%d] execution_timeout must be positive", i)
		}
		if ex.Name == "" {
			return fmt.Errorf("executor[%d]: name is required", i)
		}
		if ex.Adapter == "" {
			return fmt.Errorf("executor[%d] %q: adapter is required", i, ex.Name)
		}
		if !executor.IsRegisteredAdapter(ex.Adapter) {
			return &coreexecutor.EngineUnavailableError{Engine: ex.Name, Adapter: ex.Adapter, Source: "resolved daemon configuration", Cause: fmt.Errorf("adapter is not registered (supported: %s)", executor.SupportedAdaptersHint())}
		}
		if ex.MaxConcurrent <= 0 {
			return fmt.Errorf("executor[%d] %q: max_concurrent must be > 0, got %d", i, ex.Name, ex.MaxConcurrent)
		}
		if ex.MaxConcurrent > c.MaxConcurrent {
			return fmt.Errorf("executor[%d] %q: max_concurrent (%d) exceeds global max_concurrent (%d)", i, ex.Name, ex.MaxConcurrent, c.MaxConcurrent)
		}
		if seen[ex.Name] {
			return fmt.Errorf("executor[%d]: duplicate executor name %q", i, ex.Name)
		}
		seen[ex.Name] = true
	}
	if err := c.validateExecutorBinaryPaths(); err != nil {
		return err
	}
	if err := c.ValidateDefaultExecutor(); err != nil {
		return err
	}

	if err := ValidateWorkspacePolicy(c.WorkspacePolicy); err != nil {
		return err
	}

	if c.WorkspacePolicy == WorkspacePolicyDedicated && c.MaxConcurrent != 1 {
		return fmt.Errorf("workspace_policy %q requires max_concurrent == 1, got %d", WorkspacePolicyDedicated, c.MaxConcurrent)
	}

	return nil
}

// validateExecutorBinaryPaths preflights declared launchers on the executing
// host. Stat follows symlinks, but the recipe retains the operator's path.
func (c *Config) validateExecutorBinaryPaths() error {
	for _, ex := range c.Executors {
		if ex.BinaryPath == "" {
			continue
		}
		var cause error
		switch {
		case !filepath.IsAbs(ex.BinaryPath):
			cause = fmt.Errorf("must be absolute")
		case filepath.Clean(ex.BinaryPath) != ex.BinaryPath:
			cause = fmt.Errorf("must be clean")
		default:
			info, err := os.Stat(ex.BinaryPath)
			switch {
			case err != nil:
				cause = err
			case !info.Mode().IsRegular():
				cause = fmt.Errorf("must point to a regular file")
			case info.Mode().Perm()&0o111 == 0:
				cause = fmt.Errorf("must have an executable bit set")
			}
		}
		if cause != nil {
			return &coreexecutor.EngineUnavailableError{Engine: ex.Name, Adapter: ex.Adapter,
				Source: "resolved daemon configuration", Cause: fmt.Errorf("binary_path %q: %w", ex.BinaryPath, cause)}
		}
	}
	return nil
}

// ValidateWorkspacePolicy checks the closed vocabulary before omission defaults
// are applied by the configuration reader. It does not inspect worker resources.
func ValidateWorkspacePolicy(policy WorkspacePolicy) error {
	switch policy {
	case WorkspacePolicyShared, WorkspacePolicyWorktree, WorkspacePolicyDedicated:
		return nil
	default:
		return fmt.Errorf("workspace_policy %q is unsupported; expected %q, %q or %q", policy, WorkspacePolicyShared, WorkspacePolicyWorktree, WorkspacePolicyDedicated)
	}
}

// defaultYAMLHeader is prepended to the generated default configuration.
//
// The trailing "supported adapters" line is NOT written here: it is rendered
// from executor.SupportedAdaptersHint() by generateDefaultYAML, so the header
// cannot advertise an adapter the shipped host does not register.
const defaultYAMLHeader = `# Weft Daemon Configuration
# This file controls scheduler admission capacity and worker execution settings.
#
# Fields:
#   max_concurrent     - Outstanding scheduler run cap; per-worker execution cap
#   dispatch_interval  - How often the dispatcher checks for new eligible tasks
#   session_timeout    - Maximum wall-clock time for a single task session
#   execution_timeout  - Per-attempt cap on ONE engine execution (the lease
#                        contract's execution_timeout). Distinct from
#                        session_timeout: it bounds a single attempt inside a
#                        session, and raising session_timeout does NOT lift it.
#   drain_timeout      - Cleanup/join bound for owned scheduler preparation on stop
#   executors          - List of executor backends (name, adapter, model, max_concurrent)
#   notifications      - Optional external notifications (desktop: true/false)
`

// generateDefaultYAML marshals DefaultConfig() to YAML with a documentation header.
func generateDefaultYAML() (string, error) {
	data, err := yaml.Marshal(DefaultConfig())
	if err != nil {
		return "", fmt.Errorf("marshalling default config: %w", err)
	}
	header := defaultYAMLHeader + "# Supported adapters: " + executor.SupportedAdaptersHint() + "\n"
	return header + "\n" + string(data), nil
}

// daemonConfigWriter is the file handle GenerateDefault writes through. It is an
// interface so tests can inject a failing Close.
type daemonConfigWriter interface {
	WriteString(string) (int, error)
	Close() error
}

// openDaemonConfigFile creates the daemon config file. It is a package-level
// seam so tests can substitute a wrapper whose Close fails.
var openDaemonConfigFile = func(path string, flag int, perm os.FileMode) (daemonConfigWriter, error) {
	return os.OpenFile(path, flag, perm)
}

// GenerateDefault writes a default daemon.yaml with documented fields to
// <projectRoot>/.weft/daemon.yaml. It returns an error if the file already exists.
func GenerateDefault(projectRoot string) error {
	dir := filepath.Join(projectRoot, ".weft")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("creating .weft directory: %w", err)
	}

	content, err := generateDefaultYAML()
	if err != nil {
		return err
	}

	path := filepath.Join(dir, daemonConfigFile)
	f, err := openDaemonConfigFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("%s already exists; remove it first to regenerate", path)
		}
		return fmt.Errorf("creating daemon config: %w", err)
	}

	if _, err := f.WriteString(content); err != nil {
		if closeErr := f.Close(); closeErr != nil {
			return fmt.Errorf("writing default daemon config: %w (closing: %v)", err, closeErr)
		}
		return fmt.Errorf("writing default daemon config: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("closing default daemon config: %w", err)
	}

	return nil
}

// ExecutionDefaults freezes the catalogue without sharing option maps or timeout overrides.
func (c *Config) ExecutionDefaults() coreexecutor.ExecutionSettingsSnapshot {
	if c == nil {
		return nil
	}
	return c.executorCatalog().defaults
}

// ExecutorExecutionTimeout projects the selected catalogue entry through the shared rule.
func (c *Config) ExecutorExecutionTimeout(name string) time.Duration {
	defaults := c.executorCatalog().defaults[name]
	var fallback time.Duration
	if c != nil {
		fallback = c.ExecutionTimeout
	}
	timeout, _ := coreexecutor.ResolveExecutionTimeout(nil, nil, defaults.ExecutionTimeout, fallback)
	return timeout
}

func (d *ExecutorDefinition) UnmarshalYAML(n *yaml.Node) error {
	type plain ExecutorDefinition
	if n.Kind == yaml.MappingNode && len(n.Content)%2 != 0 {
		return fmt.Errorf("malformed executor mapping")
	}
	var fields struct {
		Options          yaml.Node `yaml:"options"`
		ExecutionTimeout yaml.Node `yaml:"execution_timeout"`
		EnvAllowlist     yaml.Node `yaml:"env_allowlist"`
	}
	if err := n.Decode(&fields); err != nil {
		return err
	}
	if node := &fields.ExecutionTimeout; node.Kind != 0 {
		var value any
		if err := node.Decode(&value); err != nil {
			return err
		}
		text, ok := value.(string)
		timeout, err := time.ParseDuration(text)
		if !ok || err != nil || timeout <= 0 {
			return fmt.Errorf("executor execution_timeout must be a positive duration string")
		}
	}
	if options := &fields.Options; options.Kind != 0 {
		if options.Kind == yaml.MappingNode && len(options.Content)%2 != 0 {
			return fmt.Errorf("malformed executor options mapping")
		}
		var values map[any]any
		if err := options.Decode(&values); err != nil {
			return err
		}
		if values == nil {
			return fmt.Errorf("executor options must be a string mapping")
		}
		for key, value := range values {
			name, keyOK := key.(string)
			_, valueOK := value.(string)
			if !keyOK || strings.TrimSpace(name) == "" || !valueOK {
				return fmt.Errorf("executor options require nonblank string keys and string values")
			}
		}
	}
	allowlist, err := decodeEnvAllowlistYAML(&fields.EnvAllowlist)
	if err != nil {
		return err
	}
	var decoded plain
	if err := n.Decode(&decoded); err != nil {
		return err
	}
	decoded.EnvAllowlist = allowlist
	*d = ExecutorDefinition(decoded)
	return nil
}
