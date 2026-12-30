package verification

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"wefthq.dev/weft/core/execproc"
	gate "wefthq.dev/weft/plugins/weft-local/internal/review"
)

func isTestImportPath(pkg string) bool {
	// Reject flags, filesystem selectors, versions, and Go's broad package patterns.
	return !strings.HasPrefix(pkg, "-") && !strings.HasPrefix(pkg, ".") && !strings.HasPrefix(pkg, "/") &&
		!strings.ContainsAny(pkg, "\\@\x00") && !strings.Contains(pkg, "...") && pkg != "all" && pkg != "std" && pkg != "cmd"
}

func isCorrectnessFailure(f gate.Finding) bool {
	return f.Severity == "CRITICAL" && f.Category == "correctness" && f.ActionClass == "AUTO_FIX"
}

func comparableExit(raw execproc.Result) bool {
	return raw.Class == execproc.ExitError && raw.ExitCode > 0 && !raw.StdoutTruncated && !raw.StderrTruncated &&
		!errors.Is(raw.Err, context.DeadlineExceeded) && !errors.Is(raw.Err, context.Canceled) && !isObservationError(raw.Err)
}

func isObservationError(err error) bool {
	_, ok := errors.AsType[*execproc.ProcessObservationError](err)
	return ok
}

func (g *BuildTestGate) compareBaseTestFailures(ctx context.Context, input VerificationInput, policy Policy, pkgs, env []string, raw execproc.Result, command string, failure Evaluation) (Evaluation, error) {
	if !slices.ContainsFunc(failure.Findings, isCorrectnessFailure) {
		return failure, nil
	}
	candidate := goTestReport(raw.Stdout, raw.Stderr)
	object, err := hex.DecodeString(input.BaseCommit)
	var base testReport
	var argv string
	var comparisonErr error
	if err == nil && (len(object) == 20 || len(object) == 32) && comparableExit(raw) && !candidate.incomplete {
		base, argv, comparisonErr = g.rerunBaseTests(ctx, input, policy, isFullSuiteSentinel(pkgs), candidate)
		if isObservationError(comparisonErr) || errors.As(comparisonErr, new(*phaseTimeout)) {
			return Evaluation{}, comparisonErr
		}
	}
	if comparisonErr != nil {
		// Even a cleanup error invalidates an otherwise populated report.
		base = testReport{}
	}
	// Keep compiler and setup diagnostics from the command when there
	// are no named tests to render. Package errors are never shared.
	var shared []string
	labels := candidate.packageFailures
	var unmatched []gate.Finding
	for f := range candidate.failures {
		if f.test != "" {
			shared, unmatched, labels = candidate.compare(base, command)
			break
		}
	}
	if !policy.qualifiedPrefix() && len(labels) > 0 {
		failure.diagnostic = reportDiagnostic(ctx, input.Root, pkgs, env, labels)
	} else if len(policy.GoTest) > 0 && !policy.qualifiedPrefix() && comparableExit(raw) && raw.StderrComplete &&
		ctx.Err() == nil && drained(ctx) && !candidate.incomplete && len(candidate.packages) == 0 && len(candidate.failures) == 0 {
		if lines, ok := lintPrecheck(raw.Stderr); ok {
			failure.diagnostic = lintDiagnostic(input.Root, env, lines)
		}
	}
	switch {
	case len(unmatched) > 0 && !policy.qualifiedPrefix():
		slices.SortFunc(unmatched, func(a, b gate.Finding) int { return strings.Compare(a.Message, b.Message) })
		failure.Findings = append(slices.DeleteFunc(failure.Findings, isCorrectnessFailure), unmatched...)
	case len(unmatched) == 0 && len(shared) > 0:
		// Keep CheckSucceeded false: a degraded pass cannot mint a receipt.
		failure.Findings = slices.DeleteFunc(failure.Findings, isCorrectnessFailure)
		failure.Blocked = failure.Blocked && len(failure.Findings) > 0
		slices.Sort(shared)
		message := fmt.Sprintf("Verification degraded for %d test failure(s) reproduced on the base", len(shared))
		if !policy.qualifiedPrefix() {
			message += fmt.Sprintf(" %s: %s. Base command: `%s`", input.BaseCommit, strings.Join(shared, ", "), argv)
		}
		failure.DegradedSummary = message
		failure.Findings = append(failure.Findings, gate.Finding{Severity: "INFO", Category: "environment", Message: message, Recommendation: new("")})
	}
	if comparisonErr != nil {
		message := "Test comparison against the base could not be completed"
		if !policy.qualifiedPrefix() {
			message = fmt.Sprintf("Test comparison against base %s could not be completed: %v", input.BaseCommit, comparisonErr)
		} else if envErr, ok := errors.AsType[*EnvironmentError](comparisonErr); ok {
			message += ": " + envErr.Error()
		}
		if timeout, ok := errors.AsType[*baseTimeout](comparisonErr); ok {
			failure.Blocked = true
			failure.TimeoutSummary = timeout.Error()
			if policy.qualifiedPrefix() {
				message += ": " + timeout.Error()
			}
		}
		failure.Findings = append(failure.Findings, gate.Finding{Severity: "INFO", Category: "environment", Message: message, ActionClass: "HUMAN_DECISION", Recommendation: new("")})
	}
	return failure, nil
}

type baseTimeout struct{ error }

func (g *BuildTestGate) rerunBaseTests(ctx context.Context, input VerificationInput, policy Policy, fullSuite bool, candidate testReport) (report testReport, argv string, err error) {
	if len(candidate.failures) == 0 {
		return testReport{}, "", errors.New("candidate output had no failing package summaries")
	}
	packages := make(map[string]struct{})
	for failure := range candidate.failures {
		packages[failure.pkg] = struct{}{}
	}
	selectors := slices.Sorted(maps.Keys(packages))
	// Use the same effective budget and go test timeout derivation as the
	// candidate run, keyed to the selected base packages.
	name, args, baseBudget := goTestCommandWithBudget(policy, selectors, fullSuite)
	argv = renderVerificationCommand(name, args)

	// The temporary clone owns its Git metadata. Only the object store is shared,
	// so the pinned commit may be checked out even if no source ref reaches it.
	dir, err := os.MkdirTemp("", "verification-base-")
	if err != nil {
		return testReport{}, argv, fmt.Errorf("create temporary base directory: %w", err)
	}
	defer func() {
		if !drained(ctx) {
			return
		}
		if cleanupErr := os.RemoveAll(dir); cleanupErr != nil {
			err = errors.Join(err, fmt.Errorf("remove temporary base clone: %w", cleanupErr))
		}
	}()
	// Resolve a symlinked temporary root so the clone and its PWD name the
	// physical directory; an unresolved spelling can miss a root-keyed overlay.
	// Keep dir on failure so the deferred cleanup still removes it.
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return testReport{}, argv, fmt.Errorf("resolve temporary base directory: %w", err)
	}
	dir = resolved
	source, err := filepath.Abs(input.Root)
	if err != nil {
		return testReport{}, argv, err
	}
	if err := reserve(ctx, "base checkout", 3, 1); err != nil {
		return testReport{}, argv, err
	}
	materialize, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	if _, err := baseGit(materialize, dir, "-c", "protocol.file.allow=always", "clone", "--quiet", "--shared", "--no-checkout", "--template=", "--", source, dir); err != nil {
		return testReport{}, argv, err
	}
	if _, err := baseGit(materialize, dir, "checkout", "--quiet", "--detach", input.BaseCommit, "--"); err != nil {
		return testReport{}, argv, err
	}
	head, err := baseGit(materialize, dir, "rev-parse", "--verify", "HEAD")
	cancel()
	if err != nil {
		return testReport{}, argv, err
	}
	if !strings.EqualFold(strings.TrimSpace(head), input.BaseCommit) {
		return testReport{}, argv, errors.New("pinned object is not the checked-out commit")
	}

	var env []string
	if len(policy.GoTest) > 0 {
		env = declaredCommandEnvironment(dir)
	}
	env = input.cache.Apply(env, dir)
	paths, err := policy.Environment.check(ctx, dir, env, input.cache)
	if err != nil {
		return testReport{}, argv, err
	}
	if err := reserve(ctx, "base tests", 2, 1); err != nil {
		return testReport{}, argv, err
	}
	raw, result := g.runTestProcess(ctx, dir, baseBudget, env, paths.binary(name), args)
	if isObservationError(raw.Err) {
		return testReport{}, argv, raw.Err
	}
	if result.DeadlineExceeded {
		return testReport{}, argv, &baseTimeout{errors.New(commandTimeoutMessage(policy, "Base test", baseBudget, name, args))}
	}
	if result.RunErr != nil && (raw.Class != execproc.ExitError || raw.ExitCode < 1) {
		return testReport{}, argv, fmt.Errorf("`%s` did not complete: %w", argv, result.RunErr)
	}
	report = goTestReport(result.Stdout, result.Stderr)
	if report.incomplete || (len(report.failures) > 0 && !comparableExit(raw)) {
		return testReport{}, argv, errors.New("incomplete or inconsistent base test report")
	}
	for _, pkg := range selectors {
		if _, ok := report.packages[pkg]; !ok {
			return testReport{}, argv, fmt.Errorf("`%s` produced no package summary for %s: %s", argv, pkg,
				truncateOutput(combineOutputs(result.Stdout, result.Stderr), 500))
		}
	}
	if err := excludeAbsentBasePackages(ctx, dir, paths.binary("go"), env, candidate.failures, report.failures); err != nil {
		return testReport{}, argv, err
	}
	return report, argv, nil
}

func localGitSettings(args []string) (argv, env []string) {
	// Prevent ambient Git configuration or repository selectors from redirecting
	// a command to the source, and require the use of local objects.
	env = slices.DeleteFunc(os.Environ(), func(entry string) bool { return strings.HasPrefix(entry, "GIT_") })
	env = append(env, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_TERMINAL_PROMPT=0",
		"GIT_NO_LAZY_FETCH=1", "GIT_NO_REPLACE_OBJECTS=1")
	argv = append([]string{"--no-optional-locks", "-c", "core.fsmonitor=false", "-c", "core.hooksPath=" + os.DevNull, "-c", "protocol.allow=never"}, args...)
	return argv, env
}

func baseGit(ctx context.Context, root string, args ...string) (string, error) {
	argv, env := localGitSettings(args)
	result := runChecked(ctx, execproc.Spec{Dir: root, Binary: "git",
		Args: argv, Env: env, ReplaceEnv: true,
		Timeout: commandTimeout, WaitDelay: execproc.CLIWaitDelay})
	if result.Err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), result.Err, truncateOutput(combineOutputs(result.Stdout, result.Stderr), 500))
	}
	if result.StdoutTruncated {
		return "", errors.New("git output truncated")
	}
	return result.Stdout, nil
}

// Go prints [setup failed] for missing packages as well as real setup failures,
// and an inherited Go workspace can resolve an import path outside the checkout.
// Confirm each shared failure belongs to a package in the base tree.
func excludeAbsentBasePackages(ctx context.Context, root, launcher string, env []string, candidate, base map[testFailure]int) error {
	sharedPackages := make(map[string]struct{})
	for failure := range candidate {
		if _, ok := base[failure]; ok {
			sharedPackages[failure.pkg] = struct{}{}
		}
	}
	if len(sharedPackages) == 0 {
		return nil
	}
	if err := reserve(ctx, "base package lookup", 2, 0); err != nil {
		return err
	}
	packages := slices.Sorted(maps.Keys(sharedPackages))
	result := runChecked(ctx, execproc.Spec{Dir: root, Binary: launcher,
		Args: append([]string{"list", "-e", "-find", "-json=ImportPath,Dir"}, packages...), Env: env, ReplaceEnv: env != nil,
		Timeout: commandTimeout, WaitDelay: execproc.CLIWaitDelay})
	if result.Err != nil {
		return fmt.Errorf("locate base packages with go list: %w: %s", result.Err, truncateOutput(result.Stderr, 500))
	}
	if result.StdoutTruncated {
		return errors.New("base package list truncated")
	}
	locations := make(map[string]string, len(packages))
	decoder := json.NewDecoder(strings.NewReader(result.Stdout))
	for {
		var pkg struct{ ImportPath, Dir string }
		if err := decoder.Decode(&pkg); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return fmt.Errorf("read base package locations: %w", err)
		}
		locations[pkg.ImportPath] = pkg.Dir
	}
	baseRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return err
	}
	for _, pkg := range packages {
		dir, ok := locations[pkg]
		if !ok {
			return fmt.Errorf("go list reported no base package location for %s", pkg)
		}
		if dir != "" {
			dir, err = filepath.EvalSymlinks(dir)
			if err != nil {
				return fmt.Errorf("resolve base package directory for %s: %w", pkg, err)
			}
		}
		rel, err := filepath.Rel(baseRoot, dir)
		if err == nil && filepath.IsLocal(rel) {
			delete(sharedPackages, pkg)
		}
	}
	maps.DeleteFunc(base, func(failure testFailure, _ int) bool {
		_, absent := sharedPackages[failure.pkg]
		return absent
	})
	return nil
}
