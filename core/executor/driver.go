package executor

import (
	"context"
	"encoding/json"
	"time"
)

// EngineDriver is the low-level interface for AI execution engines (Claude,
// Codex, Gemini, stdio). Each driver wraps a specific CLI tool and handles
// headless operation: no interactive prompts, no TTY requirement, structured
// output capture, and timeout enforcement.
//
// Implementations should be safe for concurrent use across multiple goroutines.
// The existing internal/executor/{claude,codex,stdio} adapters can be wrapped
// to satisfy this interface.
type EngineDriver interface {
	// Name returns the driver identifier (e.g., "claude", "codex", "gemini", "stdio").
	Name() string

	// Execute runs the engine with the given options and returns the result.
	// When opts.Headless is true, the driver must not attempt interactive
	// prompts or require a TTY. The context controls cancellation and
	// timeout enforcement.
	Execute(ctx context.Context, opts ExecuteOpts) (*ExecuteResult, error)

	// Capabilities reports what this driver supports.
	Capabilities() DriverCapabilities
}

// ExecuteOpts configures a single engine execution.
type ExecuteOpts struct {
	// WorkspaceDir is the absolute path to the workspace root where the
	// engine should operate.
	WorkspaceDir string `json:"workspace_dir"`

	// TaskSpec is the task description, acceptance criteria, and constraints
	// as opaque JSON. The driver passes this to the underlying engine.
	TaskSpec json.RawMessage `json:"task_spec"`

	// Headless disables interactive prompts and TTY requirements. When true,
	// the engine must operate without user interaction. All daemon-spawned
	// executions set this to true.
	Headless bool `json:"headless"`

	// Timeout is the maximum execution time. The driver should enforce this
	// via context deadline if SupportsTimeout is true. A zero value means
	// no timeout (rely on context cancellation only).
	Timeout time.Duration `json:"timeout"`

	// Env provides additional environment variables to pass to the engine
	// process. These are merged with the process environment; values here
	// override inherited variables with the same key.
	Env map[string]string `json:"env,omitempty"`
}

// ExecuteResult captures the outcome of an engine execution.
type ExecuteResult struct {
	// ExitCode is the process exit code. Zero indicates success.
	ExitCode int `json:"exit_code"`

	// Output is the captured stdout/stderr from the engine process.
	Output string `json:"output"`

	// Artifacts lists files created or modified during execution,
	// as paths relative to the workspace root.
	Artifacts []string `json:"artifacts,omitempty"`

	// Duration is the wall-clock time of the execution.
	Duration time.Duration `json:"duration"`
}

// DriverCapabilities declares what features a driver supports.
type DriverCapabilities struct {
	// SupportsHeadless indicates the driver can operate without a TTY
	// or interactive prompts. All daemon-compatible drivers must set
	// this to true.
	SupportsHeadless bool `json:"supports_headless"`

	// SupportsTimeout indicates the driver can enforce execution timeouts
	// internally (in addition to context-based cancellation).
	SupportsTimeout bool `json:"supports_timeout"`

	// SupportedEngines lists the engine names this driver can handle
	// (e.g., ["claude"], ["codex"], ["stdio"]).
	SupportedEngines []string `json:"supported_engines"`
}

// MockDriver is a test double for EngineDriver that returns configurable
// results and tracks call history.
type MockDriver struct {
	// DriverName is returned by Name().
	DriverName string

	// Caps is returned by Capabilities().
	Caps DriverCapabilities

	// Result is returned by Execute() when ExecuteFunc is nil and Err is nil.
	Result *ExecuteResult

	// Err is returned by Execute() when ExecuteFunc is nil.
	Err error

	// ExecuteFunc, when set, overrides the default Execute behavior.
	// This allows tests to implement custom logic (e.g., blocking until
	// context cancellation for timeout tests).
	ExecuteFunc func(ctx context.Context, opts ExecuteOpts) (*ExecuteResult, error)

	// LastOpts records the most recent ExecuteOpts passed to Execute().
	LastOpts ExecuteOpts

	// CallCount tracks the number of times Execute() has been called.
	CallCount int
}

// Name returns the configured driver name.
func (m *MockDriver) Name() string {
	return m.DriverName
}

// Execute returns the configured result or delegates to ExecuteFunc.
func (m *MockDriver) Execute(ctx context.Context, opts ExecuteOpts) (*ExecuteResult, error) {
	m.CallCount++
	m.LastOpts = opts

	if m.ExecuteFunc != nil {
		return m.ExecuteFunc(ctx, opts)
	}
	if m.Err != nil {
		return nil, m.Err
	}
	return m.Result, nil
}

// Capabilities returns the configured driver capabilities.
func (m *MockDriver) Capabilities() DriverCapabilities {
	return m.Caps
}
