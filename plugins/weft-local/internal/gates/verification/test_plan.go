package verification

import (
	"context"
	"errors"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
)

func nestedEnvironment(env []string, dir string) []string {
	if env == nil {
		env = os.Environ()
	}
	out := []string{"PWD=" + dir, "GOENV=off", "GOFLAGS=", "GO111MODULE=on", "GOWORK=off", "GOPROXY=off", "GONOPROXY=none", "GOVCS=*:off", "GOSUMDB=off", "GOTOOLCHAIN=path"}
	for _, pair := range env {
		key, _, _ := strings.Cut(pair, "=")
		switch strings.ToUpper(key) {
		case "PWD", "GOENV", "GOFLAGS", "GO111MODULE", "GOWORK", "GOPROXY", "GONOPROXY", "GOVCS", "GOSUMDB", "GOTOOLCHAIN":
			continue
		}
		out = append(out, pair)
	}
	return out
}

// Only a loader error can explain a cold cache. A test printing the
// same message must never hide an assertion or compiler failure.
func cacheMiss(raw execproc.Result) bool {
	if !comparableExit(raw) || !raw.StderrComplete {
		return false
	}
	const suffix = "module lookup disabled by GOPROXY=off"
	missing := map[string]bool{}
	pkg := ""
	for _, line := range strings.Split(raw.Stderr, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case line == "", strings.HasPrefix(line, "go: downloading "):
		case strings.HasPrefix(line, "# "):
			pkg = strings.TrimPrefix(line, "# ")
		case strings.HasSuffix(line, suffix) && (pkg != "" || strings.HasPrefix(line, "go: ")):
			missing[pkg] = true
		default:
			return false
		}
	}
	if len(missing) == 0 {
		return false
	}
	if strings.TrimSpace(raw.Stdout) == "" {
		return missing[""]
	}
	report := goTestReport(raw.Stdout, raw.Stderr)
	if report.incomplete || len(report.packageFailures) == 0 {
		return false
	}
	for _, f := range report.packageFailures {
		if f.kind != "setup failed" || !missing[f.pkg] {
			return false
		}
	}
	for f := range report.failures {
		if f.test != "" || !missing[f.pkg] || !strings.HasSuffix(strings.TrimSpace(f.detail), "[setup failed]") {
			return false
		}
	}
	return true
}

func (e testEntry) validate(root string) error {
	m := newSelectionModules(root)
	for _, pkg := range e.packages {
		candidate := path.Join(e.dir, strings.TrimSuffix(pkg, "..."))
		owner, err := m.owner(candidate, false)
		if err != nil {
			return err
		}
		if owner != e.dir {
			return unresolved(e.dir)
		}
	}
	return nil
}

func (e testEntry) prerequisiteFailure(root string, raw execproc.Result) error {
	switch {
	case raw.Class == execproc.StartError:
		return e.validate(root)
	case comparableExit(raw) && raw.Stdout == "" && strings.HasPrefix(raw.Stderr, "go: cannot find ") && strings.Contains(raw.Stderr, " in PATH"):
		return &EnvironmentError{Kind: "tool_missing", Item: "compatible Go toolchain"}
	case cacheMiss(raw):
		return &EnvironmentError{Kind: cacheMissingKind, Item: "prewarm the verification module cache and retry"}
	}
	return nil
}

const cacheMissingKind = "module_cache_missing"

func phaseFailure(input VerificationInput, policy Policy, err error) (Evaluation, error) {
	var failure *EnvironmentError
	if policy.qualifiedPrefix() && errors.As(err, &failure) && (failure.Kind == unresolvedKind || failure.Kind == replacementKind) {
		failure.Item = "selected Go module"
	}
	if input.LandingEnv != nil {
		return Evaluation{}, err
	}
	return environmentFailure(err)
}

// The checkout runs last. Only its failure can be excused by the base.
func (g *BuildTestGate) runPlan(ctx, phase context.Context, end time.Time,
	input VerificationInput, policy Policy, env []string, paths resolvedTools,
	plan testPlan, timeout time.Duration, record *ReceiptBuild,
) (Evaluation, error) {
	landing := input.LandingEnv != nil
	if plan.nested() {
		record.InvocationCount = len(plan)
	}
	for _, entry := range plan {
		nested := entry.dir != "."
		dir, prefix, childEnv := input.Root, policy.GoTest, env
		if nested {
			if err := entry.validate(input.Root); err != nil {
				return phaseFailure(input, policy, err)
			}
			abs, err := filepath.Abs(filepath.Join(input.Root, entry.dir))
			if err != nil {
				return phaseFailure(input, policy, unresolved(entry.dir))
			}
			dir = abs
			prefix = []string{"go", "test", "-mod=readonly"}
			childEnv = nestedEnvironment(env, dir)
		}
		if ctx.Err() != nil {
			return Evaluation{}, ctx.Err()
		}
		if !end.IsZero() {
			timeout = time.Until(end)
			if timeout <= 0 || goTestPerBinaryTimeout(timeout) >= timeout {
				if landing {
					return Evaluation{}, context.DeadlineExceeded
				}
				return timeoutEvaluation("Candidate test budget exhausted"), nil
			}
		}
		name, args := goTestCommand(prefix, entry.packages, timeout)
		raw, result := g.runTestProcess(phase, dir, timeout, childEnv, paths.binary(name), args)
		if ctx.Err() != nil {
			return Evaluation{}, ctx.Err()
		}
		if executor.ProcessObservationFailure(raw.Err) != nil {
			return Evaluation{}, raw.Err
		}
		if !drained(ctx) {
			return Evaluation{}, errors.New("verification process drain unconfirmed")
		}
		if result.DeadlineExceeded || (!end.IsZero() && time.Until(end) <= 0) {
			if landing {
				return Evaluation{}, context.DeadlineExceeded
			}
			return timeoutEvaluation(commandTimeoutMessage(policy, "Candidate test", timeout, name, args)), nil
		}
		if raw.Class != execproc.Success || raw.ExitCode != 0 || raw.Err != nil {
			if nested {
				if err := entry.prerequisiteFailure(input.Root, raw); err != nil {
					return phaseFailure(input, policy, err)
				}
			}
			if landing {
				if raw.Class == execproc.ExitError && raw.ExitCode > 0 {
					return Evaluation{DirectFailure: true}, nil
				}
				return Evaluation{}, errors.New("verification command did not produce an evaluated exit")
			}
			findings, blocked := commandFindings(ctx, result, timeout, name, args)
			if len(findings) == 0 {
				return Evaluation{}, errors.New("verification test did not produce an evaluated exit")
			}
			failure := prefixFailure(policy, "test", result, findings, blocked || nested)
			if nested {
				return failure, nil
			}
			return g.compareBaseTestFailures(ctx, input, policy, entry.packages, env, raw, renderVerificationCommand(name, args), failure)
		}
		record.Selection = "tested"
		if plan.nested() {
			record.Invocations = append(record.Invocations, ReceiptInvocation{entry.dir, entry.packages, new(raw.ExitCode)})
		} else {
			record.TestRC = new(raw.ExitCode)
		}
	}
	if plan.nested() && !record.validInvocations() {
		return Evaluation{}, errors.New("invalid verification invocation evidence")
	}
	return Evaluation{CheckSucceeded: true}, nil
}
