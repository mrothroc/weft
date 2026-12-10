package cliexec

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/gitcompat"
	"wefthq.dev/weft/internal/executor/engineenv"
)

const deniedPushURL = "weft-disabled-push://blocked/"
const launchGitOutputLimit = 32 * 1024
const launchGitBudget = 5 * time.Second

// Preparation errors deliberately contain no Git stderr, paths or metadata.
var errLaunchGit = errors.New("engine launch Git configuration unavailable")

func gitConfigEnv(env []string, remotes []string) []string {
	return gitPushConfigEnv(env, remotes, true)
}

var baseLaunchGitConfig = [][2]string{
	{"credential.helper", ""},
	{"credential.interactive", "false"},
	{"core.askPass", "/usr/bin/false"},
	{"protocol.weft-disabled-push.allow", "never"},
	{"url." + deniedPushURL + ".pushInsteadOf", ""},
	{"maintenance.auto", "false"},
}

func gitPushConfigEnv(env []string, remotes []string, reset bool) []string {
	pairs := append([][2]string(nil), baseLaunchGitConfig...)
	for _, remote := range remotes {
		if reset {
			pairs = append(pairs, [2]string{"remote." + remote + ".pushurl", ""})
		}
		pairs = append(pairs, [2]string{"remote." + remote + ".pushurl", deniedPushURL})
	}
	return countedGitConfigEnv(env, pairs)
}

func countedGitConfigEnv(env []string, pairs [][2]string) []string {
	result := append([]string(nil), env...)
	result = append(result, "GIT_CONFIG_COUNT="+strconv.Itoa(len(pairs)))
	for i, pair := range pairs {
		suffix := strconv.Itoa(i)
		result = append(result, "GIT_CONFIG_KEY_"+suffix+"="+pair[0], "GIT_CONFIG_VALUE_"+suffix+"="+pair[1])
	}
	return result
}

// LaunchGitUnavailableError refuses unverified launch preparation. Its public
// message and causes deliberately exclude paths and underlying Git/OS errors.
type LaunchGitUnavailableError struct {
	Reason string
	cause  error
}

func (*LaunchGitUnavailableError) Error() string {
	return "engine launch refused: Git is required to verify push protection. Install or repair Git, use executable Git from ordinary filesystem directories on PATH, and verify the intended workspace is accessible and trusted. Push protection remains enabled."
}
func (e *LaunchGitUnavailableError) Unwrap() []error {
	if e.cause == nil {
		return []error{errLaunchGit}
	}
	return []error{errLaunchGit, e.cause}
}
func unavailableGit(reason string, cause error) error {
	return &LaunchGitUnavailableError{Reason: reason, cause: cause}
}

func launchDirectory(dir string) (string, error) {
	if dir == "" {
		return os.Getwd()
	}
	return filepath.Abs(dir)
}

func noRepositoryDiagnostic(stderr string) bool {
	if stderr == "fatal: not a git repository (or any of the parent directories): .git\n" {
		return true
	}
	const prefix = "fatal: not a git repository (or any parent up to mount point "
	const suffix = ")\nStopping at filesystem boundary (GIT_DISCOVERY_ACROSS_FILESYSTEM not set).\n"
	if !strings.HasPrefix(stderr, prefix) || !strings.HasSuffix(stderr, suffix) {
		return false
	}
	mount := strings.TrimSuffix(strings.TrimPrefix(stderr, prefix), suffix)
	return filepath.IsAbs(mount) && !strings.ContainsAny(mount, "\x00\r\n")
}

func (v *launchGitVerification) prepare(inv Invocation, gitEnv []string, hasEnginePath, empty bool) (string, []string, error) {
	type workspace struct {
		dir, root string
	}
	ws, err := runLaunchGitStep(v, launchGitWorkspace, func() (workspace, error) {
		var ws workspace
		dir, err := launchDirectory(inv.Dir)
		if err != nil {
			return ws, unavailableGit("cwd_unavailable", nil)
		}
		ws.dir, ws.root = dir, inv.GitWorkspace
		if ws.root == "" {
			ws.root = dir
		} else if !filepath.IsAbs(ws.root) {
			return ws, unavailableGit("invalid_workspace", nil)
		}
		return ws, nil
	}, nil)
	if err != nil {
		return "", nil, err
	}
	cwd, root := ws.dir, ws.root
	env := engineenv.Overlay(gitEnv, []string{"PWD=" + root})
	baseGuard := gitConfigEnv(nil, nil)
	baseline := engineenv.Overlay(env, baseGuard)
	git, err := v.lookup(baseline)
	if err != nil {
		return "", nil, err
	}
	if err := v.checkVersion(git, root, baseline, gitcompat.CheckWithTimeout); err != nil {
		var requirement *gitcompat.RequirementError
		if errors.As(err, &requirement) {
			return "", nil, fmt.Errorf("%w: %w", errLaunchGit, requirement)
		}
		if errors.Is(err, errLaunchGit) {
			return "", nil, err
		}
		return "", nil, unavailableGit("discovery_failed", nil)
	}
	run := func(step launchGitStep, childEnv []string, args ...string) (execproc.Result, error) {
		return v.probe(step, execproc.Spec{Binary: git, Args: args, Dir: root, Env: childEnv, ReplaceEnv: true, MaxCaptureBytes: launchGitOutputLimit, WaitDelay: 100 * time.Millisecond})
	}
	discovery, err := run(launchGitDiscovery, baseline, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return "", nil, err
	}
	if discovery.Class == execproc.ExitError && discovery.ExitCode == 128 && discovery.Stdout == "" && noRepositoryDiagnostic(discovery.Stderr) {
		return cwd, baseGuard, nil
	}
	gitdir := strings.TrimSuffix(discovery.Stdout, "\n")
	if discovery.Class != execproc.Success || discovery.Err != nil || discovery.Stderr != "" || discovery.Stdout != gitdir+"\n" || !filepath.IsAbs(gitdir) || strings.ContainsAny(gitdir, "\x00\r\n") {
		return "", nil, unavailableGit("discovery_failed", nil)
	}
	if empty {
		return "", nil, incompatibleEnvAllowlist("Git push protection")
	}
	if !hasEnginePath {
		return "", nil, fmt.Errorf("%w: env_allowlist must retain PATH for Git push protection", errLaunchGit)
	}
	runSuccess := func(step launchGitStep, childEnv []string, args ...string) (string, error) {
		result, err := run(step, childEnv, args...)
		if err != nil {
			return "", err
		}
		if result.Class != execproc.Success || result.Err != nil || result.Stderr != "" {
			return "", unavailableGit("metadata_failed", nil)
		}
		return result.Stdout, nil
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		if stopped := v.interruption(launchGitConfig, time.Now()); stopped != nil {
			return "", nil, stopped
		}
		return "", nil, unavailableGit("probe_failed", nil)
	}
	value := hex.EncodeToString(nonce[:])
	// The nonce belongs to this probe alone and never reaches the engine.
	probePairs := append(append([][2]string(nil), baseLaunchGitConfig...), [2]string{"weft.launchProbe", value})
	probe := countedGitConfigEnv(env, probePairs)
	observed, err := runSuccess(launchGitConfig, probe, "config", "--get-all", "weft.launchProbe")
	if err != nil {
		return "", nil, err
	}
	if observed != value+"\n" {
		return "", nil, unavailableGit("probe_failed", nil)
	}
	output, err := runSuccess(launchGitRemotes, baseline, "remote")
	if err != nil {
		return "", nil, err
	}
	var remotes []string
	for _, remote := range strings.Split(strings.TrimSuffix(output, "\n"), "\n") {
		if remote == "" {
			continue
		}
		if len(remote) > 1024 || strings.ContainsAny(remote, "\x00\r\n") || strings.HasPrefix(remote, "-") {
			return "", nil, errLaunchGit
		}
		remotes = append(remotes, remote)
	}
	if err := v.prepareAdhocScratch(root, gitdir, inv.AdhocScratch); err != nil {
		return "", nil, err
	}
	verify := func(step launchGitStep, candidate []string) (bool, error) {
		for _, remote := range remotes {
			resolved, err := runSuccess(step, candidate, "remote", "get-url", "--push", "--all", remote)
			if err != nil {
				return false, err
			}
			if resolved != deniedPushURL+"\n" {
				return false, nil
			}
		}
		return true, nil
	}
	// Keep reset protection on modern Git. Only a semantic mismatch permits A.
	for _, reset := range []bool{true, false} {
		var candidate []string
		if v.scratch == nil {
			candidate = gitPushConfigEnv(nil, remotes, reset)
		} else {
			candidate, err = runLaunchGitStep(v, launchGitScopedConfig, func() ([]string, error) {
				return v.scratch.configEnv(remotes, reset)
			}, nil)
			if err != nil {
				return "", nil, err
			}
		}
		step := launchGitReset
		if !reset {
			step = launchGitFallback
		}
		verified, err := verify(step, engineenv.Overlay(env, candidate))
		if err != nil {
			return "", nil, err
		}
		if verified {
			return cwd, candidate, nil
		}
	}
	return "", nil, diagnoseLaunchGit(func(env []string, args ...string) (string, error) {
		return runSuccess(launchGitDiagnosis, env, args...)
	}, baseline, errLaunchGit)
}
