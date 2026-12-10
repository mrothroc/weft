package fleetssh

import (
	"context"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"wefthq.dev/weft/core/execproc"
)

const defaultAdmissionBudget = 30 * time.Second

type Probe struct {
	Executable string
	Args       []string
	Env        []string
}

type PreflightConfig struct {
	OS               string
	Budget           time.Duration
	Engines          []string
	Git, GitEndpoint string
	GitSSH           SSHConfig
	RunProbe         func(context.Context, Probe) error
}

type LaunchAdmissionError struct {
	Phase, Code string
}

func (e *LaunchAdmissionError) Error() string     { return e.Phase + ": " + e.Code }
func (e *LaunchAdmissionError) ErrorCode() string { return e.Code }

func admissionError(code string) *LaunchAdmissionError {
	return &LaunchAdmissionError{Phase: "launch_admission", Code: code}
}

func admissionBudget(budget time.Duration) time.Duration {
	if budget == 0 {
		return defaultAdmissionBudget
	}
	return budget
}

func fleetOS(osName string) bool {
	return osName == "darwin" || osName == "linux"
}

// RunPreflight gives all probes one budget. Configured executables receive
// version arguments, and the Git endpoint is inspected with ls-remote only.
func RunPreflight(parent context.Context, cfg PreflightConfig) error {
	budget := admissionBudget(cfg.Budget)
	ctx, cancel := context.WithTimeout(parent, budget)
	defer cancel()
	if cfg.OS == "" {
		cfg.OS = runtime.GOOS
	}
	if !fleetOS(cfg.OS) || budget < 0 || len(cfg.Engines) == 0 || !filepath.IsAbs(cfg.Git) {
		return admissionError(codePreflightFailed)
	}
	if !matchingGitEndpoint(cfg.GitEndpoint, cfg.GitSSH) {
		return admissionError(codePreflightFailed)
	}
	sshArgs, err := sshOptions(cfg.GitSSH)
	if err != nil {
		return admissionError(codePreflightFailed)
	}
	probes := make([]Probe, 0, len(cfg.Engines)+2)
	for _, engine := range cfg.Engines {
		if !filepath.IsAbs(engine) {
			return admissionError(codePreflightFailed)
		}
		probes = append(probes, Probe{Executable: engine, Args: []string{"--version"}, Env: controlledEnv()})
	}

	run := cfg.RunProbe
	if run == nil {
		dir, err := os.MkdirTemp("", "weft-fleet-preflight-")
		if err != nil {
			return admissionError(codePreflightFailed)
		}
		defer func() { _ = os.RemoveAll(dir) }()
		run = func(ctx context.Context, probe Probe) error {
			// Run outside the checkout and stop Git from discovering any
			// enclosing repository or its local configuration.
			return execproc.Run(ctx, execproc.Spec{
				Binary: probe.Executable, Args: probe.Args, Env: probe.Env, ReplaceEnv: true,
				Dir: dir, WaitDelay: execproc.CLIWaitDelay, MaxCaptureBytes: 4096,
			}).Err
		}
	}
	probes = append(probes,
		Probe{Executable: cfg.Git, Args: []string{"--version"}, Env: controlledEnv()},
		Probe{Executable: cfg.Git, Args: []string{"ls-remote", cfg.GitEndpoint}, Env: gitProbeEnv(cfg.GitSSH.executable(), sshArgs)},
	)
	for _, probe := range probes {
		err := ctx.Err()
		if err == nil {
			err = run(ctx, probe)
		}
		switch {
		case errors.Is(ctx.Err(), context.DeadlineExceeded):
			return admissionError(codePreflightTimeout)
		case ctx.Err() != nil || err != nil:
			return admissionError(codePreflightFailed)
		}
	}
	return nil
}

func matchingGitEndpoint(endpoint string, cfg SSHConfig) bool {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "ssh" || u.User == nil || u.User.Username() != cfg.User || u.Path == "" ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || !strings.EqualFold(u.Hostname(), cfg.Host) {
		return false
	}
	_, password := u.User.Password()
	port := u.Port()
	if port == "" {
		port = "22"
	}
	return !password && port == strconv.Itoa(cfg.port())
}

func gitProbeEnv(executable string, args []string) []string {
	parts := append([]string{executable}, args...)
	for i, part := range parts {
		parts[i] = "'" + strings.ReplaceAll(part, "'", "'\"'\"'") + "'"
	}
	return append(controlledEnv(),
		"GIT_SSH_COMMAND="+strings.Join(parts, " "), "GIT_SSH_VARIANT=ssh",
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_DIR="+os.DevNull, "GIT_TERMINAL_PROMPT=0",
		"GIT_ALLOW_PROTOCOL=ssh", "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=protocol.version", "GIT_CONFIG_VALUE_0=0",
	)
}
