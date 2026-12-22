package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/internal/mcp/docs"
	"wefthq.dev/weft/internal/plugin"
)

const (
	proofFile = "proof.txt"
	proofBase = "foreground proof pending\n"
	proofDone = "foreground proof complete\n"
	prompt    = "Change the only line in proof.txt to 'foreground proof complete' followed by a newline. Commit only that file in the current repository. Keep the result local."
)

type liveOptions struct {
	weft     string
	evidence string
}

func live(ctx context.Context, plan launchPlan, options liveOptions) error {
	if !filepath.IsAbs(options.weft) || options.evidence == "" {
		return errors.New("live requires an absolute --weft path and a new --evidence directory")
	}
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) {
		return errors.New("live requires an absolute operator HOME")
	}
	home, err = filepath.EvalSymlinks(home)
	if err != nil {
		return errors.New("cannot resolve operator HOME")
	}
	homeState := filepath.Join(home, ".weft")
	before, beforeErr := snapshotHome(homeState)
	report := preflight(ctx, plan, probeBudget)
	protectedState, err := filepath.EvalSymlinks(homeState)
	if errors.Is(err, os.ErrNotExist) {
		// A dangling link is ambiguous. Refuse before an evidence path can
		// create or populate its target.
		if _, err := os.Lstat(homeState); !errors.Is(err, os.ErrNotExist) {
			return errors.New("cannot resolve operator Weft state")
		}
		protectedState = homeState
	} else if err != nil {
		return errors.New("cannot resolve operator Weft state")
	}
	evidence, err := newEvidenceDir(options.evidence, protectedState)
	if err != nil {
		return err
	}
	if err := writeJSON(filepath.Join(evidence, "preflight.json"), report); err != nil {
		return err
	}

	var scratch, version string
	var blocked string
	switch {
	case beforeErr != nil:
		blocked = "home_state_unreadable"
	case !slices.ContainsFunc(report.Engines, func(e enginePreflight) bool {
		return (e.Engine == "claude" || e.Engine == "codex") && e.blockedBy() == ""
	}):
		blocked = "no_required_cell_ready"
	default:
		scratch, err = newScratch(protectedState)
		if err != nil {
			blocked = "scratch_setup_failed"
		} else {
			version, blocked = captureNavigation(ctx, options.weft, scratch, evidence)
		}
	}

	records := make(map[string]foregroundRecord)
	for _, engine := range report.Engines {
		record := foregroundRecord{
			Engine: engine.Engine, WeftVersion: version, EnginePath: engine.Binary.Path,
			EngineVersion: engine.Version.Version, Model: engine.Configuration.Model,
			ModelSource: engine.Configuration.ModelSource, Timeout: engine.Configuration.Timeout,
		}
		record.Reason = engine.blockedBy()
		switch {
		case engine.Engine == "pi" || engine.Engine == "opencode":
			if engine.Binary.Status == absent {
				record.Reason = "cli_absent"
			} else {
				record.Reason = "live_cell_out_of_scope"
			}
		case record.Reason != "":
		case blocked != "":
			record.Reason = blocked
		default:
			cell := filepath.Join(scratch, engine.Engine)
			record.Reason = runCell(ctx, options.weft, cell, evidence, engine, &record)
		}
		records[engine.Engine] = record
	}

	after, afterErr := snapshotHome(homeState)
	state := homeAssessment{Verdict: "NOT VERIFIED", Reason: "home_state_unreadable", Source: "manifest", Changes: []homeChange{}}
	if beforeErr == nil && afterErr == nil {
		state = compareHome(before, after)
	}
	if err := writeJSON(filepath.Join(evidence, "home-state.json"), state); err != nil {
		return err
	}
	for _, engine := range report.Engines {
		record := records[engine.Engine]
		cell := filepath.Join(evidence, engine.Engine)
		if err := os.MkdirAll(cell, 0700); err != nil {
			return err
		}
		if err := writeJSON(filepath.Join(cell, "foreground.json"), record); err != nil {
			return err
		}
	}
	matrix := buildMatrix(report, records, state)
	if err := writeMatrix(evidence, matrix); err != nil {
		return err
	}
	if !matrix.Complete {
		return errors.New("required foreground or home-invariant evidence is incomplete; see matrix.md")
	}
	return nil
}

func newEvidenceDir(path, homeState string) (string, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(absolute))
	if err != nil {
		return "", errors.New("evidence parent must exist")
	}
	path = filepath.Join(parent, filepath.Base(absolute))
	if within(homeState, path) {
		return "", errors.New("evidence directory must be outside operator Weft state")
	}
	if err := os.Mkdir(path, 0700); err != nil {
		return "", fmt.Errorf("create new evidence directory: %w", err)
	}
	return path, nil
}

func newScratch(homeState string) (string, error) {
	parent, err := filepath.EvalSymlinks(os.TempDir())
	if err != nil || within(homeState, parent) {
		return "", errors.New("scratch parent is unavailable or inside operator Weft state")
	}
	return os.MkdirTemp(parent, "weft-foreground-")
}

func within(root, path string) bool {
	relative, err := filepath.Rel(root, path)
	return err == nil && filepath.IsLocal(relative)
}

func disabledPlugins() ([]string, error) {
	discovered, err := plugin.Discover("", true)
	if err != nil {
		return nil, err
	}
	names := []string{"weft-local"}
	for _, candidate := range discovered {
		names = append(names, candidate.Manifest.Name)
	}
	slices.Sort(names)
	return slices.Compact(names), nil
}

func writeJSON(path string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0600) // #nosec G703 -- every caller joins a fixed file name under the operator-named evidence directory of this local proof tool.
}

// Keep the engine's environment and login session. Remove ambient Weft
// routing/credentials and inherited Git settings for the disposable repos.
func cellEnv(root, home string) []string {
	env := slices.DeleteFunc(os.Environ(), func(entry string) bool {
		key, _, _ := strings.Cut(entry, "=")
		return strings.HasPrefix(key, "WEFT_") || strings.HasPrefix(key, "GIT_") ||
			(home != "" && key == "HOME")
	})
	env = append(env, "WEFT_RUNTIME_DIR="+filepath.Join(root, "runtime"),
		"WEFT_ADHOC_AUTHORITY_ROOT="+filepath.Join(root, "authority"),
		"WEFT_BUNDLED_PLUGIN_CACHE="+filepath.Join(root, "bundle"),
		"GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
	if home != "" {
		env = append(env, "HOME="+home)
	}
	return env
}

func prepareCell(root string) (string, error) {
	for _, name := range []string{"repo", "runtime", "authority"} {
		if err := os.MkdirAll(filepath.Join(root, name), 0700); err != nil {
			return "", err
		}
	}
	return filepath.Join(root, "repo"), nil
}

func command(ctx context.Context, dir string, env []string, timeout time.Duration, path string, args ...string) execproc.Result {
	return execproc.Run(ctx, execproc.Spec{
		Binary: path, Args: args, Dir: dir, Env: env, ReplaceEnv: true, Timeout: timeout,
		WaitDelay: time.Second, MaxCaptureBytes: 1 << 20,
	})
}

// The Makefile stamps `git describe --tags --always --dirty`; this repo's
// tags carry a module prefix, e.g. "core/v0.2.0-219-gfc9783467".
var stampedVersion = regexp.MustCompile(`^weft version (?:(?:[a-z][a-z0-9-]{0,31}/)?v?[0-9][a-zA-Z0-9.+_-]{0,127}|[a-f][a-f0-9]{6,63}(?:-dirty)?)$`)

func captureNavigation(ctx context.Context, weft, scratch, evidence string) (string, string) {
	root := filepath.Join(scratch, "navigation")
	repo, err := prepareCell(root)
	if err != nil || os.Mkdir(filepath.Join(root, "home"), 0700) != nil ||
		os.Mkdir(filepath.Join(repo, ".weft"), 0700) != nil {
		return "", "navigation_setup_failed"
	}
	env := cellEnv(root, filepath.Join(root, "home"))
	result := command(ctx, repo, env, probeBudget, weft, "--version")
	version := strings.TrimSpace(result.Stdout)
	if result.Class != execproc.Success || result.Err != nil || !stampedVersion.MatchString(version) {
		return "", "host_version_unverified"
	}
	for _, help := range []struct {
		name string
		args []string
		want string
	}{
		{"dispatch-help.txt", []string{"tasks", "dispatch", "--help"}, "--placement"},
		{"run-help.txt", []string{"run", "--help"}, "inspect"},
	} {
		result := command(ctx, repo, env, probeBudget, weft, help.args...)
		if !usableOutput(result, help.want) || os.WriteFile(filepath.Join(evidence, help.name), []byte(result.Stdout), 0600) != nil {
			return version, "help_evidence_unavailable"
		}
	}
	for _, topic := range []string{"executor-adapters", "agent-supervision"} {
		body := command(ctx, repo, env, probeBudget, weft, "docs", "get", "--topic", topic)
		origin := command(ctx, repo, env, probeBudget, weft, "docs", "get", "--topic", topic, "--provenance")
		var provenance docs.Provenance
		if !usableOutput(body, "--placement") || !usableOutput(origin, "rendered_sha256") ||
			json.Unmarshal([]byte(origin.Stdout), &provenance) != nil || provenance.Topic != topic ||
			(topic == "agent-supervision" && provenance.Owner != "weft-local") ||
			(provenance.RenderedSHA256 != docs.Digest(body.Stdout) && provenance.RenderedSHA256 != docs.Digest(strings.TrimSuffix(body.Stdout, "\n"))) ||
			os.WriteFile(filepath.Join(evidence, topic+".md"), []byte(body.Stdout), 0600) != nil ||
			writeJSON(filepath.Join(evidence, topic+"-provenance.json"), provenance) != nil {
			return version, "docs_evidence_unavailable"
		}
	}
	return version, ""
}

func usableOutput(result execproc.Result, want string) bool {
	return result.Class == execproc.Success && result.Err == nil && !result.StdoutTruncated && strings.Contains(result.Stdout, want)
}

func runCell(ctx context.Context, weft, root, evidence string, engine enginePreflight, record *foregroundRecord) string {
	if ctx.Err() != nil {
		return "operator_interrupted"
	}
	if !engine.sameBinary() {
		return "executable_changed"
	}
	disabled, err := disabledPlugins()
	if err != nil {
		return "user_plugins_unverified"
	}
	repo, err := prepareCell(root)
	if err != nil {
		return "scratch_setup_failed"
	}
	env := cellEnv(root, "")
	gitPath, err := exec.LookPath("git")
	if err != nil {
		return "git_unavailable"
	}
	git := func(args ...string) (string, bool) {
		got := command(context.WithoutCancel(ctx), repo, env, probeBudget, gitPath, args...)
		return got.Stdout, got.Class == execproc.Success && got.Err == nil && !got.StdoutTruncated
	}
	base, ok := seedRepo(repo, engine, disabled, git)
	if !ok {
		return "scratch_setup_failed"
	}
	artifact := filepath.Join(evidence, engine.Engine)
	if err := os.Mkdir(artifact, 0700); err != nil {
		return "evidence_directory_unavailable"
	}
	if !poolAbsent(ctx, weft, repo, env) {
		return "pool_absence_unconfirmed"
	}
	if !engine.sameBinary() {
		return "executable_changed"
	}

	args := liveArgs(engine.Engine, *engine.Configuration.Model, repo)
	record.Argv = append([]string{weft}, args...)
	timeout, err := time.ParseDuration(*engine.Configuration.Timeout)
	if err != nil {
		return "invalid_execution_timeout"
	}
	output, exit, exited := foregroundCommand(ctx, repo, env, timeout, weft, args)
	record.NoPoolObserved = poolAbsent(context.WithoutCancel(ctx), weft, repo, env)
	record.RuntimeStateWitness = runtimeWitness(root, repo)
	if !exited {
		return "dispatch_did_not_settle"
	}
	record.ExitStatus = &exit
	outcome, runID, result, valid := terminalEvidence(output, repo, exit)
	record.Outcome, record.RunID, record.Result = outcome, runID, result
	if !valid {
		return "terminal_evidence_unavailable"
	}
	if exit != 0 || outcome != "completed" {
		return "dispatch_failed"
	}
	patch, verified := verifyGitResult(base, result, git)
	if !verified {
		return "git_result_mismatch"
	}
	if err := os.WriteFile(filepath.Join(artifact, "result.patch"), []byte(patch), 0600); err != nil {
		return "patch_evidence_unavailable"
	}
	record.Patch = "result.patch"
	record.GitVerified = true
	return ""
}

func liveArgs(engine, model, repo string) []string {
	return []string{"tasks", "dispatch", "--placement", "adhoc", "--prompt", prompt,
		"--executor", engine, "--model", model, "--root", repo}
}

const (
	runIDField  = `[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}`
	commitField = `[a-f0-9]{40}|[a-f0-9]{64}`
)

var runIDPattern = regexp.MustCompile(`^` + runIDField + `$`)
var commitPattern = regexp.MustCompile(`^(?:` + commitField + `)$`)
var terminalLine = regexp.MustCompile(`^outcome=(completed|range_completed|gate_refused|refused|infrastructure_error|escalated|unassigned|failed|environment_problem|execution_timeout|run_timeout|engine_rate_limited|engine_unauthenticated|lease_lost|recovery_required|delivery_unconfirmed|interrupted) exit_code=([0-9]+) run="(` + runIDField + `|)" placement=adhoc provider_terminal=([a-z_]+) report_kind="([a-z_]*)"(?: |$)`)
var resultLine = regexp.MustCompile(`^result=(validated|partial) repository=("(?:[^"\\]|\\.)*") ref="(refs/heads/[A-Za-z0-9._/-]+)" base="(` + commitField + `)" head="(` + commitField + `)"$`)

func terminalEvidence(output, repo string, exit int) (string, string, *resultRef, bool) {
	var terminal, result []string
	terminalCount, resultCount := 0, 0
	for line := range strings.SplitSeq(strings.TrimSpace(output), "\n") {
		if strings.HasPrefix(line, "outcome=") {
			terminalCount++
			terminal = terminalLine.FindStringSubmatch(line)
		}
		if strings.HasPrefix(line, "result=") {
			resultCount++
			result = resultLine.FindStringSubmatch(line)
		}
	}
	output = strings.TrimSpace(output)
	last := output[strings.LastIndexByte(output, '\n')+1:]
	if terminalCount != 1 || len(terminal) == 0 || !terminalLine.MatchString(last) || terminal[2] != strconv.Itoa(exit) {
		return "", "", nil, false
	}
	outcome, id := terminal[1], terminal[3]
	var reference *resultRef
	if resultCount == 1 && len(result) != 0 {
		if locator, err := strconv.Unquote(result[2]); err == nil && locator == filepath.Join(repo, ".git") {
			reference = &resultRef{locator, result[3], result[4], result[5]}
		}
	}
	if exit != 0 {
		return outcome, id, reference, true
	}
	if outcome != "completed" || id == "" || terminal[4] != "confirmed" || terminal[5] != "complete" ||
		reference == nil || result[1] != "validated" {
		return outcome, id, nil, false
	}
	return outcome, id, reference, true
}
