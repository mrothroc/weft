package pi

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/cliexec"
	"wefthq.dev/weft/internal/executor/engineenv"
)

var _ executor.ModelReadinessProbe = (*Executor)(nil)

func (e *Executor) ProbeReadiness(ctx context.Context) (executor.Readiness, error) {
	return e.ProbeReadinessForModel(ctx, e.config.Model)
}

func (e *Executor) ProbeReadinessForModel(ctx context.Context, model string) (executor.Readiness, error) {
	return probeReadiness(ctx, e.config.BinaryPath, model, e.config.EnvAllowlist)
}

var _ executor.ModelReadinessProbe = (*WorkerAdapter)(nil)

func (e *WorkerAdapter) ProbeReadiness(ctx context.Context) (executor.Readiness, error) {
	return e.ProbeReadinessForModel(ctx, e.cfg.Model)
}

func (e *WorkerAdapter) ProbeReadinessForModel(ctx context.Context, model string) (executor.Readiness, error) {
	return probeReadiness(ctx, e.cfg.Binary, model, e.cfg.EnvAllowlist)
}

var _ executor.ModelReadinessProbe = (*sessionExecutor)(nil)

func (e *sessionExecutor) ProbeReadiness(ctx context.Context) (executor.Readiness, error) {
	return e.ProbeReadinessForModel(ctx, e.cfg.Model)
}

func (e *sessionExecutor) ProbeReadinessForModel(ctx context.Context, model string) (executor.Readiness, error) {
	return probeReadiness(ctx, e.binary, model, e.cfg.EnvAllowlist)
}

// Bare patterns can resolve to a different provider depending on available
// credentials. Only ask about a literal provider/model.
func probeReadiness(ctx context.Context, binary, model string, allowlist []string) (executor.Readiness, error) {
	provider := executor.ModelProvider("pi", model)
	_, id, _ := strings.Cut(model, "/")
	if ctx.Err() != nil || provider == "" || id == "" || strings.HasPrefix(model, "-") || strings.ContainsAny(model, " \t\r\n*?[]\\\x00") {
		return executor.ReadinessUnknown, nil
	}
	env, err := cliexec.ProbeEnv(os.Environ(), "pi", allowlist)
	if err != nil {
		return executor.ReadinessUnknown, err
	}
	switch filepath.Base(binary) {
	case "pig":
		// Only PiG has this subcommand. On stock pi positional words can start a turn.
		if !filepath.IsAbs(binary) {
			return executor.ReadinessUnknown, nil
		}
		result := execproc.Run(execproc.WithoutValues(ctx), execproc.Spec{
			Binary:          binary,
			Args:            []string{"auth", "check", "--model", model, "--json", "--no-refresh"},
			Env:             env,
			ReplaceEnv:      true,
			Timeout:         executor.DefaultReadinessProbeTimeout,
			WaitDelay:       100 * time.Millisecond,
			MaxCaptureBytes: 8192,
		})
		if ctx.Err() == nil {
			return pigReadiness(result, provider), nil
		}
	case "pi":
		if provider == "openrouter" {
			return stockRouterReadiness(ctx, env), nil
		}
	}
	return executor.ReadinessUnknown, nil
}

func pigReadiness(r execproc.Result, provider string) executor.Readiness {
	if r.StdoutTruncated || r.StderrTruncated || r.Stderr != "" {
		return executor.ReadinessUnknown
	}
	var reply struct {
		Provider string `json:"provider"`
		Status   string `json:"status"`
		AuthType string `json:"authType"`
		Reason   string `json:"reason"`
	}
	if jsonstrict.Decode([]byte(r.Stdout), &reply) != nil || reply.Provider != provider {
		return executor.ReadinessUnknown
	}
	switch {
	case r.Class == execproc.Success && r.Err == nil && r.ExitCode == 0 && reply.Status == "ready" && reply.Reason == "":
		return executor.ReadinessReady
	case r.Class == execproc.ExitError && r.ExitCode == 1 && reply.Status == "not_ready" && reply.Reason == "credentials_not_configured" && reply.AuthType == "":
		return executor.ReadinessUnavailable
	}
	return executor.ReadinessUnknown
}

// A stalled home mount must neither hold up admission nor accumulate lookups.
var profileChecks = make(chan struct{}, 4)

func stockRouterReadiness(ctx context.Context, env []string) executor.Readiness {
	var home string
	custom := false
	for _, kv := range engineenv.Project(env, []string{"HOME", "OPENROUTER_API_KEY", "PI_CODING_AGENT_DIR", "XDG_CONFIG_HOME"}) {
		name, value, _ := strings.Cut(kv, "=")
		switch name {
		case "OPENROUTER_API_KEY":
			if strings.TrimSpace(value) != "" {
				return executor.ReadinessReady
			}
		case "HOME":
			home = value
		default:
			custom = true
		}
	}
	if custom || !filepath.IsAbs(home) || filepath.Clean(home) != home {
		return executor.ReadinessUnknown
	}
	ctx, cancel := execproc.TimeoutContext(ctx, executor.DefaultReadinessProbeTimeout, nil)
	defer cancel()
	select {
	case profileChecks <- struct{}{}:
	default:
		return executor.ReadinessUnknown
	}
	absent := make(chan bool, 1)
	go func() {
		defer func() { <-profileChecks }()
		absent <- missingProfile(home)
	}()
	select {
	case missing := <-absent:
		if missing && ctx.Err() == nil {
			return executor.ReadinessUnavailable
		}
	case <-ctx.Done():
	}
	return executor.ReadinessUnknown
}

// Never read login files. Only a missing directory below a known home
// rules out a saved login. Links and other lookup errors are inconclusive.
func missingProfile(home string) bool {
	for _, dir := range []string{home, filepath.Join(home, ".pi"), filepath.Join(home, ".pi", "agent")} {
		info, err := os.Lstat(dir)
		if err != nil {
			return dir != home && os.IsNotExist(err)
		}
		if !info.IsDir() {
			return false
		}
	}
	return false
}
