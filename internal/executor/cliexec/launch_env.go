package cliexec

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/internal/executor/engineenv"
	"wefthq.dev/weft/internal/redaction"
)

var gitPromptEnv = []string{
	"GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=/usr/bin/false",
	"SSH_ASKPASS=/usr/bin/false", "SSH_ASKPASS_REQUIRE=never",
}

var gitConfigInputs = []string{
	"HOME", "USERPROFILE", "XDG_CONFIG_HOME",
	"GIT_CONFIG_GLOBAL", "GIT_CONFIG_SYSTEM", "GIT_CONFIG_NOSYSTEM", "GIT_CONFIG",
}

// RunEnvironmentPaths are supplied by the adapter from its per-run directories.
type RunEnvironmentPaths struct {
	GoCache, GolangCILintCache string
}

func (p RunEnvironmentPaths) environment() ([]string, error) {
	var env []string
	for _, path := range []struct{ name, value string }{
		{"GOCACHE", p.GoCache}, {"GOLANGCI_LINT_CACHE", p.GolangCILintCache},
	} {
		if path.value == "" {
			continue
		}
		if !filepath.IsAbs(path.value) {
			return nil, fmt.Errorf("engine launch cache path for %s must be absolute", path.name)
		}
		env = append(env, path.name+"="+path.value)
	}
	return env, nil
}

func incompatibleEnvAllowlist(requirement string) error {
	return fmt.Errorf("engine launch refused: empty env_allowlist cannot supply %s", requirement)
}

// PreparedEngineLaunch carries a complete child environment and its Git guard.
type PreparedEngineLaunch struct {
	Dir      string
	Env      []string
	finished time.Time
	scratch  *launchGitScratch
}

// Close releases scratch ownership. A started process without drain evidence,
// or an uncertain start, can still be using the guard files.
func (p PreparedEngineLaunch) Close(ctx context.Context, started bool, err error) {
	if p.scratch == nil {
		return
	}
	var observation *execproc.ProcessObservationError
	retain := errors.As(err, &observation) ||
		(started && !execproc.HasProcessObserver(ctx) && !execproc.HasProcessEvidenceCollector(ctx))
	p.scratch.close(retain)
}

// PrepareEngineLaunch applies the same policy before CLI and streaming launches.
func PrepareEngineLaunch(ctx context.Context, inv Invocation, inherited []string, started time.Time) (PreparedEngineLaunch, error) {
	return prepareEngineLaunch(ctx, inv, inherited, started, launchGitHooks{})
}

func prepareEngineLaunch(ctx context.Context, inv Invocation, inherited []string, started time.Time, hooks launchGitHooks) (PreparedEngineLaunch, error) {
	selected, err := engineenv.SelectEngineEnv(inherited, inv.AdapterKind, inv.EnvAllowlist)
	if err != nil {
		return PreparedEngineLaunch{}, err
	}
	runEnv, err := inv.RunPaths.environment()
	if err != nil {
		return PreparedEngineLaunch{}, err
	}
	identity, err := managedCommitEnv(ctx, inv)
	if err != nil {
		return PreparedEngineLaunch{}, err
	}
	empty := inv.EnvAllowlist != nil && len(inv.EnvAllowlist) == 0
	if empty {
		switch {
		case len(identity) != 0:
			return PreparedEngineLaunch{}, incompatibleEnvAllowlist("managed.commit_identity")
		case inv.TaskToken != "":
			return PreparedEngineLaunch{}, incompatibleEnvAllowlist("the bound task token")
		case len(runEnv) != 0 || inv.AdhocScratch != nil:
			return PreparedEngineLaunch{}, incompatibleEnvAllowlist("run-owned cache paths")
		}
	}

	// Weft resolves Git on its own runtime PATH. Admitted Git config locators
	// make verification match the engine's view of the repository.
	hostRuntimeEnv := engineenv.RuntimeEnv(inherited)
	gitEnv := engineenv.Overlay(hostRuntimeEnv, engineenv.Project(selected, gitConfigInputs))
	prompts := gitPromptEnv
	if facts, ok := ctx.Value(managedLaunchGitKey{}).(executor.ManagedWorkspaceGit); ok && facts.PrivateStore {
		selected = slices.DeleteFunc(selected, func(kv string) bool { return strings.HasPrefix(kv, "GIT_") })
		prompts = []string{"GIT_TERMINAL_PROMPT=0", "SSH_ASKPASS_REQUIRE=never", "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_SYSTEM=" + os.DevNull, "GIT_CONFIG_NOSYSTEM=1"}
		gitEnv = hostRuntimeEnv
	}
	gitEnv = engineenv.Overlay(gitEnv, append([]string{"LC_ALL=C"}, prompts...))
	gitPath := engineenv.Project(selected, []string{"PATH"})
	hasVerifiedEnginePath := len(gitPath) > 0 && slices.Equal(gitPath, engineenv.Project(hostRuntimeEnv, []string{"PATH"}))
	v, cancel := newLaunchGitVerification(ctx, inv.Timeout, started, hooks)
	defer cancel()
	dir, guard, err := v.prepare(inv, gitEnv, hasVerifiedEnginePath, empty)
	finished := time.Now()
	if err == nil {
		err = v.interruption(v.step, finished)
	}
	v.observe("", started, finished, err)
	if err != nil {
		prepared := PreparedEngineLaunch{scratch: v.scratch}
		prepared.Close(ctx, false, nil)
		return PreparedEngineLaunch{}, err
	}

	prepared := PreparedEngineLaunch{Dir: dir, Env: selected, finished: finished, scratch: v.scratch}
	if empty {
		return prepared, nil
	}
	owned := append(runEnv, "PWD="+dir)
	owned = append(owned, prompts...)
	owned = append(owned, guard...)
	owned = append(owned, identity...)
	if inv.TaskToken != "" {
		if err := redaction.Issued.Admit(inv.TaskToken); err != nil {
			prepared.Close(ctx, false, nil)
			return PreparedEngineLaunch{}, err
		}
		owned = append(owned, plugin.TaskTokenEnvKey+"="+inv.TaskToken)
	}
	prepared.Env = engineenv.Overlay(selected, owned)
	return prepared, nil
}

// ProbeEnv applies the adapter's launch allowlist to an authentication probe.
// Probes receive no bound task token or per-run paths.
func ProbeEnv(inherited []string, adapter string, allowlist []string) ([]string, error) {
	selected, err := engineenv.SelectEngineEnv(inherited, adapter, allowlist)
	if err != nil || allowlist != nil && len(allowlist) == 0 {
		return selected, err
	}
	return engineenv.Overlay(selected, gitPromptEnv), nil
}
