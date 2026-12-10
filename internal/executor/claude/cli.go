// Package claude contains the Claude adapter. This file defines only the
// Claude command spec; subprocess mechanics live in internal/executor/cliexec
// and core/execproc.
package claude

import (
	"fmt"
	"time"

	"wefthq.dev/weft/internal/executor"
)

// Config holds configuration for the Claude CLI wrapper.
type Config struct {
	EnvAllowlist []string
	BinaryPath   string        // defaults to "claude"
	Model        string        // --model flag value
	MaxTokens    int           // --max-tokens flag value
	Timeout      time.Duration // execution timeout

	// Resolve the configured name at probe time, keeping construction lookup-free.
	probeLookPath executor.LookPathFunc
}

// DefaultConfig returns a Config with sensible defaults.
func DefaultConfig() Config {
	return Config{
		BinaryPath: "claude",
	}
}

// buildArgs returns the claude argv. The prompt is sent via stdin, never argv.
//
// Deliberate behavior change: the old direct exec path set no WaitDelay and
// could hang indefinitely if claude leaked a grandchild holding the stdout pipe.
// Launching through cliexec.Run applies execproc.CLIWaitDelay (post-#594).
func buildArgs(config Config) []string {
	args := streamJSONArgs()
	if config.Model != "" {
		args = append(args, "--model", config.Model)
	}
	if config.MaxTokens > 0 {
		args = append(args, "--max-tokens", fmt.Sprintf("%d", config.MaxTokens))
	}
	return args
}

func streamJSONArgs() []string {
	return []string{"--print", "--verbose", "--output-format", "stream-json", "--include-partial-messages"}
}
