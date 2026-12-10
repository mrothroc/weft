package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/internal/executor/builtins"
	"wefthq.dev/weft/internal/executor/codex"
)

const (
	ready      = "ready"
	absent     = "absent"
	unverified = "unverified"
)

type check struct {
	Status string `json:"status"`
	Reason string `json:"reason"`
}

type binaryCheck struct {
	check
	Path *string `json:"path"`
}

type versionCheck struct {
	check
	Version *string `json:"version"`
}

type minimumCheck struct {
	check
	Minimum *string `json:"minimum"`
}

type configurationCheck struct {
	check
	Adapter     string  `json:"adapter"`
	Model       *string `json:"requested_model"`
	ModelSource string  `json:"model_source"`
	Timeout     *string `json:"execution_timeout"`
}

type processCheck struct {
	check
	Groups          check `json:"process_groups"`
	IdentitySignals check `json:"identity_bound_signaling"`
}

type credentialCheck struct {
	check
	AuthMethod *string `json:"auth_method"`
}

type enginePreflight struct {
	Engine        string             `json:"engine"`
	Binary        binaryCheck        `json:"binary"`
	Version       versionCheck       `json:"version"`
	Minimum       minimumCheck       `json:"adapter_minimum"`
	Configuration configurationCheck `json:"configuration"`
	Process       processCheck       `json:"process_primitives"`
	Credentials   credentialCheck    `json:"credentials"`
	binaryInfo    os.FileInfo
}

type platform struct {
	OS   string `json:"os"`
	Arch string `json:"arch"`
}

type preflightReport struct {
	SchemaVersion int               `json:"schema_version"`
	Host          platform          `json:"host"`
	Engines       []enginePreflight `json:"engines"`
}

type launchPlan struct {
	claudeModel string
	codexModel  string
	timeout     time.Duration
}

var modelID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._:/+@-]{0,127}$`)
var releaseVersion = regexp.MustCompile(`^[0-9]{1,6}\.[0-9]{1,6}\.[0-9]{1,6}$`)
var versionLine = regexp.MustCompile(`^(?:(?:pi|opencode|claude(?:-code)?) )?v?([0-9]{1,6}\.[0-9]{1,6}\.[0-9]{1,6})(?: \(Claude Code\))?$`)

func preflight(ctx context.Context, plan launchPlan, probeTimeout time.Duration) preflightReport {
	host := platform{OS: runtime.GOOS, Arch: runtime.GOARCH}
	report := preflightReport{SchemaVersion: 1, Host: host}
	process := processCheck{
		check:           check{absent, "unsupported_platform"},
		Groups:          check{absent, "process_groups_unsupported"},
		IdentitySignals: check{unverified, "no_read_only_signal_check"},
	}
	if execproc.ProcessGroupsSupported() {
		process.Groups = check{ready, "process_groups_supported"}
	}
	if process.Groups.Status == ready && (host.OS == "darwin" || host.OS == "linux") {
		process.check = check{ready, "foreground_platform_supported"}
	}
	for _, name := range builtins.DefaultEngineNames() {
		row := enginePreflight{Engine: name, Process: process, Configuration: plan.configuration(name)}
		row.probe(ctx, probeTimeout)
		report.Engines = append(report.Engines, row)
	}
	return report
}

func (p launchPlan) configuration(engine string) configurationCheck {
	cfg := configurationCheck{Adapter: engine, ModelSource: "engine_default", check: check{absent, "execution_timeout_required"}}
	if p.timeout > 0 && p.timeout <= time.Duration(1<<63-1)-time.Minute {
		duration := p.timeout.String()
		cfg.Timeout = &duration
		cfg.check = check{ready, "launch_settings_resolved"}
	}

	var model string
	switch engine {
	case "claude":
		model = p.claudeModel
	case "codex":
		model = p.codexModel
	}
	if modelID.MatchString(model) {
		cfg.Model, cfg.ModelSource = &model, "flag"
	} else if engine == "claude" || engine == "codex" {
		cfg.ModelSource = "unset"
		cfg.check = check{absent, "valid_model_flag_required"}
	}
	return cfg
}

func (e *enginePreflight) probe(ctx context.Context, timeout time.Duration) {
	e.Binary.check = check{unverified, "executable_lookup_failed"}
	e.Version.check = check{unverified, "engine_cli_unresolved"}
	e.Minimum.check = e.Version.check
	e.Credentials.check = e.Version.check
	if e.Engine == "codex" {
		minimum := codex.MinimumVersion
		e.Minimum.Minimum = &minimum
	}
	path, err := exec.LookPath(e.Engine)
	if err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			e.Binary.check = check{absent, "cli_absent"}
		}
		return
	}
	path, err = filepath.Abs(path)
	if err != nil {
		return
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return
	}
	e.Binary = binaryCheck{check{ready, "executable_found"}, &path}
	e.binaryInfo = info

	versionTimeout := timeout
	if e.Engine == "codex" {
		versionTimeout = min(versionTimeout, codex.VersionProbeBudget)
	}
	metadata := runProbe(ctx, path, versionTimeout, e.Engine == "codex", "--version")
	e.readVersion(metadata)
	e.Credentials = probeCredentials(ctx, e.Engine, path, timeout)
	if !e.sameBinary() {
		e.Binary.check = check{unverified, "executable_changed"}
	}
}

func (e enginePreflight) sameBinary() bool {
	if e.Binary.Path == nil || e.binaryInfo == nil {
		return false
	}
	now, err := os.Stat(*e.Binary.Path)
	return err == nil && os.SameFile(e.binaryInfo, now) &&
		e.binaryInfo.Size() == now.Size() && e.binaryInfo.ModTime().Equal(now.ModTime())
}

func (e *enginePreflight) readVersion(result execproc.Result) {
	switch {
	case result.Class == execproc.Timeout:
		e.Version.check = check{unverified, "version_probe_timeout"}
	case result.Class != execproc.Success || result.Err != nil:
		e.Version.check = check{unverified, "version_probe_failed"}
	default:
		e.Version.check = check{unverified, "malformed_version"}
	}
	e.Minimum.check = e.Version.check
	if result.Class != execproc.Success || result.Err != nil || result.StdoutTruncated {
		return
	}

	if e.Engine == "codex" {
		version, ok := codex.ParseVersion(result.Stdout)
		if !ok {
			return
		}
		// Retain the numeric release. Build metadata and arbitrary prerelease
		// labels are subprocess text. Compare the full parsed version.
		release, _, _ := strings.Cut(version, "-")
		release, _, _ = strings.Cut(release, "+")
		if !releaseVersion.MatchString(release) {
			return
		}
		e.Version = versionCheck{check{ready, "version_identified"}, &release}
		e.Minimum.check = check{ready, "meets_minimum"}
		if !codex.MeetsMinimumVersion(version) {
			e.Minimum.check = check{absent, "below_minimum"}
		}
		return
	}
	match := versionLine.FindStringSubmatch(strings.TrimSpace(result.Stdout))
	if len(match) == 2 {
		e.Version = versionCheck{check{ready, "version_identified"}, &match[1]}
		e.Minimum.check = check{ready, "no_adapter_minimum"}
	}
}

func probeCredentials(ctx context.Context, engine, path string, timeout time.Duration) credentialCheck {
	switch engine {
	case "claude":
		return claudeCredentials(runProbe(ctx, path, timeout, false, "auth", "status", "--json"))
	case "codex":
		result := runProbe(ctx, path, timeout, false, "login", "status")
		if result.Class == execproc.Success && result.Err == nil {
			return credentialCheck{check: check{ready, "login_status_ok"}}
		}
		return credentialCheck{check: check{unverified, "login_status_unconfirmed"}}
	default:
		return credentialCheck{check: check{unverified, "no_supported_safe_probe"}}
	}
}

func claudeCredentials(result execproc.Result) credentialCheck {
	unknown := credentialCheck{check: check{unverified, "auth_status_unconfirmed"}}
	if result.StdoutTruncated || (result.Class != execproc.Success && result.Class != execproc.ExitError) {
		return unknown
	}
	var status struct {
		LoggedIn   *bool  `json:"loggedIn"`
		AuthMethod string `json:"authMethod"`
	}
	if json.Unmarshal([]byte(result.Stdout), &status) != nil || status.LoggedIn == nil {
		return unknown
	}
	switch status.AuthMethod {
	case "none":
		if !*status.LoggedIn && result.Class == execproc.ExitError && result.ExitCode == 1 {
			return credentialCheck{check{absent, "logged_out"}, &status.AuthMethod}
		}
	case "claude.ai", "oauth_token", "api_key", "api_key_helper", "third_party":
		if *status.LoggedIn && result.Class == execproc.Success && result.Err == nil {
			return credentialCheck{check{ready, "logged_in"}, &status.AuthMethod}
		}
	}
	return unknown
}

func runProbe(ctx context.Context, path string, timeout time.Duration, replaceEnv bool, args ...string) execproc.Result {
	return execproc.Run(ctx, execproc.Spec{
		Binary: path, Args: args, Timeout: timeout, WaitDelay: time.Second, MaxCaptureBytes: 8192, ReplaceEnv: replaceEnv,
	})
}

func (e enginePreflight) blockedBy() string {
	for _, prerequisite := range []check{e.Binary.check, e.Version.check, e.Minimum.check, e.Configuration.check, e.Process.check, e.Credentials.check} {
		if prerequisite.Status != ready {
			return prerequisite.Reason
		}
	}
	return ""
}
