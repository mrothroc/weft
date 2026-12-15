package verification

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"wefthq.dev/weft/core/execproc"
	gate "wefthq.dev/weft/plugins/weft-local/internal/review"
	execcore "wefthq.dev/weft/plugins/weft-local/internal/verification"
)

type testFailure struct {
	pkg  string
	test string // Empty denotes a package-level failure.
}

type testReport struct {
	packages    map[string]struct{}
	failures    map[testFailure]struct{}
	diagnostics string
}

// Go emits each package's verbose test output before its tab-delimited summary.
// Keep streams separate so diagnostics from one cannot alter the other's package block.
func goTestReport(stdout, stderr string) testReport {
	report := testReport{packages: make(map[string]struct{}), failures: make(map[testFailure]struct{})}
	for _, stream := range []string{stdout, stderr} {
		var tests []string
		for line := range strings.SplitSeq(stream, "\n") {
			if trimmed := strings.TrimSpace(line); strings.HasPrefix(trimmed, "--- FAIL: ") {
				if test := extractTestName(trimmed); test != "" {
					tests = append(tests, test)
				}
				continue
			}
			status, summary, ok := strings.Cut(line, "\t")
			status = strings.TrimRight(status, " ")
			if !ok || (status != "FAIL" && status != "ok" && status != "?") {
				continue
			}
			fields := strings.Fields(summary)
			if len(fields) == 0 || !isTestImportPath(fields[0]) {
				continue
			}
			pkg := fields[0]
			report.packages[pkg] = struct{}{}
			if status == "FAIL" {
				switch {
				case len(tests) == 0, strings.HasSuffix(strings.TrimSpace(summary), "[build failed]"), strings.HasSuffix(strings.TrimSpace(summary), "[setup failed]"):
					report.failures[testFailure{pkg: pkg}] = struct{}{}
				default:
					for _, test := range tests {
						report.failures[testFailure{pkg: pkg, test: test}] = struct{}{}
					}
				}
			}
			tests = tests[:0]
		}
	}
	return report
}

func isTestImportPath(pkg string) bool {
	// Reject flags, filesystem selectors, versions, and Go's broad package patterns.
	return !strings.HasPrefix(pkg, "-") && !strings.HasPrefix(pkg, ".") && !strings.HasPrefix(pkg, "/") &&
		!strings.ContainsAny(pkg, "\\@\x00") && !strings.Contains(pkg, "...") && pkg != "all" && pkg != "std" && pkg != "cmd"
}

func isCorrectnessFailure(f gate.Finding) bool {
	return f.Severity == "CRITICAL" && f.Category == "correctness" && f.ActionClass == "AUTO_FIX"
}

func (g *BuildTestGate) compareBaseTestFailures(ctx context.Context, input VerificationInput, policy Policy, fullSuite bool, candidate execcore.ExecResult, findings []gate.Finding) ([]gate.Finding, error) {
	if !slices.ContainsFunc(findings, isCorrectnessFailure) {
		return findings, nil
	}
	// Match changedGoPackages' pinned object-ID check even when its Git diff failed.
	object, err := hex.DecodeString(input.BaseCommit)
	if err != nil || (len(object) != 20 && len(object) != 32) {
		return findings, nil
	}
	candidateReport := goTestReport(candidate.Stdout, candidate.Stderr)
	base, argv, err := g.rerunBaseTests(ctx, input, policy, fullSuite, candidateReport)
	if err != nil {
		if _, observed := errors.AsType[*execproc.ProcessObservationError](err); policy.qualifiedPrefix() && observed {
			return nil, err
		}
		message := "Test comparison against the base could not be completed"
		if !policy.qualifiedPrefix() {
			message = fmt.Sprintf("Test comparison against base %s could not be completed: %v", input.BaseCommit, err)
		} else if failure, ok := errors.AsType[*EnvironmentError](err); ok {
			message += ": " + failure.Error()
		}
		return append(findings, gate.Finding{Severity: "INFO", Category: "environment", Message: message, ActionClass: "HUMAN_DECISION", Recommendation: new("")}), nil
	}
	var shared []testFailure
	for failure := range candidateReport.failures {
		if _, ok := base.failures[failure]; ok {
			shared = append(shared, failure)
		}
	}
	if len(shared) == 0 {
		return findings, nil
	}
	if len(shared) != len(candidateReport.failures) {
		message := "Some test failures reproduce on the base"
		if !policy.qualifiedPrefix() {
			message = fmt.Sprintf("Test failures shared with base %s: %s", input.BaseCommit, summarizeTestFailures(slices.Values(shared)))
		}
		return append(findings, gate.Finding{Severity: "INFO", Category: "environment", Message: message, ActionClass: "HUMAN_DECISION", Recommendation: new("")}), nil
	}
	message := "Test failures reproduce on the base"
	if !policy.qualifiedPrefix() {
		message = fmt.Sprintf("Test failures reproduce on the base %s and are not attributed to the change. Base command: `%s`\nCandidate failures: %s\nBase failures: %s",
			input.BaseCommit, argv, summarizeTestFailures(slices.Values(shared)), summarizeTestFailures(maps.Keys(base.failures)))
		for _, finding := range findings {
			if isCorrectnessFailure(finding) {
				message += "\nCandidate diagnostics:\n" + finding.Message
				break
			}
		}
		if base.diagnostics != "" {
			message += "\nBase diagnostics:\n" + base.diagnostics
		}
	}
	return append(slices.DeleteFunc(findings, isCorrectnessFailure), gate.Finding{
		Severity: "CRITICAL", Category: "environment", ActionClass: "HUMAN_DECISION", Message: message, Recommendation: new(""),
	}), nil
}

func summarizeTestFailures(failures iter.Seq[testFailure]) string {
	const limit = 20
	var labels []string
	for failure := range failures {
		test := failure.test
		if test == "" {
			test = "[package]"
		}
		labels = append(labels, failure.pkg+" "+test)
	}
	slices.Sort(labels)
	return fmt.Sprintf("%d (%s)", len(labels), strings.Join(labels[:min(len(labels), limit)], ", "))
}

func (g *BuildTestGate) rerunBaseTests(ctx context.Context, input VerificationInput, policy Policy, fullSuite bool, candidate testReport) (report testReport, argv string, err error) {
	if len(candidate.failures) == 0 {
		return testReport{}, "", errors.New("candidate output had no failing package summaries")
	}
	packages := make(map[string]struct{})
	for failure := range candidate.failures {
		packages[failure.pkg] = struct{}{}
	}
	selectors := slices.Sorted(maps.Keys(packages))
	name, args := goTestCommand(policy.GoTest, selectors)
	argv = renderVerificationCommand(name, args)

	// The temporary clone owns its Git metadata. Only the object store is shared,
	// so the pinned commit may be checked out even if no source ref reaches it.
	dir, err := os.MkdirTemp("", "verification-base-")
	if err != nil {
		return testReport{}, argv, fmt.Errorf("create temporary base directory: %w", err)
	}
	defer func() {
		if cleanupErr := os.RemoveAll(dir); cleanupErr != nil {
			err = errors.Join(err, fmt.Errorf("remove temporary base clone: %w", cleanupErr))
		}
	}()
	source, err := filepath.Abs(input.Root)
	if err != nil {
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
	paths, err := policy.Environment.check(ctx, dir, env)
	if err != nil {
		return testReport{}, argv, err
	}
	timeout := scaleTimeout(len(selectors))
	if fullSuite {
		timeout = wildcardTimeout()
	}
	if policy.TestTimeout > 0 {
		timeout = policy.TestTimeout
	}
	raw, result := g.runTestProcess(ctx, dir, timeout, env, paths.binary(name), args)
	if _, observed := errors.AsType[*execproc.ProcessObservationError](raw.Err); policy.qualifiedPrefix() && observed {
		return testReport{}, argv, raw.Err
	}
	if result.DeadlineExceeded {
		return testReport{}, argv, fmt.Errorf("`%s` timed out", argv)
	}
	if result.RunErr != nil && (raw.Class != execproc.ExitError || raw.ExitCode < 1) {
		return testReport{}, argv, fmt.Errorf("`%s` did not complete: %w", argv, result.RunErr)
	}
	report = goTestReport(result.Stdout, result.Stderr)
	report.diagnostics = truncateOutput(combineOutputs(result.Stdout, result.Stderr), 1000)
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
	result := execproc.Run(ctx, execproc.Spec{Dir: root, Binary: "git",
		Args: argv, Env: env, ReplaceEnv: true,
		Timeout: commandTimeout, WaitDelay: execproc.CLIWaitDelay})
	if result.Err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), result.Err, truncateOutput(combineOutputs(result.Stdout, result.Stderr), 500))
	}
	return result.Stdout, nil
}

// Go prints [setup failed] for missing packages as well as real setup failures,
// and an inherited Go workspace can resolve an import path outside the checkout.
// Confirm each shared failure belongs to a package in the base tree.
func excludeAbsentBasePackages(ctx context.Context, root, launcher string, env []string, candidate, base map[testFailure]struct{}) error {
	sharedPackages := make(map[string]struct{})
	for failure := range candidate {
		if _, ok := base[failure]; ok {
			sharedPackages[failure.pkg] = struct{}{}
		}
	}
	if len(sharedPackages) == 0 {
		return nil
	}
	packages := slices.Sorted(maps.Keys(sharedPackages))
	result := execproc.Run(ctx, execproc.Spec{Dir: root, Binary: launcher,
		Args: append([]string{"list", "-e", "-find", "-json=ImportPath,Dir"}, packages...), Env: env, ReplaceEnv: env != nil,
		Timeout: commandTimeout, WaitDelay: execproc.CLIWaitDelay})
	if result.Err != nil {
		return fmt.Errorf("locate base packages with go list: %w: %s", result.Err, truncateOutput(result.Stderr, 500))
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
	maps.DeleteFunc(base, func(failure testFailure, _ struct{}) bool {
		_, absent := sharedPackages[failure.pkg]
		return absent
	})
	return nil
}
