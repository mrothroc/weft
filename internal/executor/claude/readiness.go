package claude

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/cliexec"
)

// claudeAuthStatusArgs is the exact probe argv. It must never carry a prompt or
// an execution subcommand: `auth status` only reads local credential state.
var claudeAuthStatusArgs = []string{"auth", "status"}

// claudeProbeCaptureBytes bounds the probe output the adapter will parse.
const claudeProbeCaptureBytes = 8192

// ProbeReadiness runs `claude auth status` against the adapter's configured
// binary with its configured environment allowlist. It only reads local
// credential state and never starts a model turn.
// Exit 0 with a parseable "loggedIn": true is Ready; exit 1 with a parseable
// "loggedIn": false is Unavailable; every other combination (unparseable,
// contradictory or another exit) is Unknown so dispatch proceeds. The context
// deadline (the preflight's DefaultReadinessProbeTimeout, or a shorter
// configured one) bounds the wait. A configured binary_path is used as is;
// otherwise the registry's stored lookPath resolves the name at probe time, and
// a resolution failure reports Unknown without launching anything.
func (e *ClaudeCodeExecutor) ProbeReadiness(ctx context.Context) (executor.Readiness, error) {
	binary := e.config.BinaryPath
	if e.config.probeLookPath != nil {
		resolved, err := e.config.probeLookPath(binary)
		if err != nil {
			return executor.ReadinessUnknown, nil
		}
		binary = resolved
	}
	allowlist := e.config.EnvAllowlist
	env, err := cliexec.ProbeEnv(os.Environ(), "claude", allowlist)
	if err != nil {
		return executor.ReadinessUnknown, err
	}
	result := execproc.Run(execproc.WithoutValues(ctx), execproc.Spec{
		Binary:          binary,
		Args:            claudeAuthStatusArgs,
		Env:             env,
		ReplaceEnv:      true,
		Timeout:         executor.DefaultReadinessProbeTimeout,
		WaitDelay:       100 * time.Millisecond,
		MaxCaptureBytes: claudeProbeCaptureBytes,
	})
	switch {
	case result.Class == execproc.Success && result.Err == nil:
		if loggedIn, ok := parseClaudeAuthStatus(result.Stdout); ok && loggedIn {
			return executor.ReadinessReady, nil
		}
	case result.Class == execproc.ExitError && result.ExitCode == 1:
		if loggedIn, ok := parseClaudeAuthStatus(result.Stdout); ok && !loggedIn {
			return executor.ReadinessUnavailable, nil
		}
	}
	return executor.ReadinessUnknown, nil
}

// parseClaudeAuthStatus reads the CLI's JSON status. A missing "loggedIn" field is
// not a parseable answer, so the caller treats it as Unknown.
func parseClaudeAuthStatus(stdout string) (loggedIn, ok bool) {
	var status struct {
		LoggedIn *bool `json:"loggedIn"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(stdout)), &status); err != nil {
		return false, false
	}
	if status.LoggedIn == nil {
		return false, false
	}
	return *status.LoggedIn, true
}

var _ executor.ReadinessProbe = (*ClaudeCodeExecutor)(nil)
