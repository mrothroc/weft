// Package verification provides deterministic gates that verify code builds and tests pass.
package verification

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strconv"
	"strings"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/plugins/weft-local/internal/gatecache"
	"wefthq.dev/weft/plugins/weft-local/internal/gates/remedy"
	gate "wefthq.dev/weft/plugins/weft-local/internal/review"
	execcore "wefthq.dev/weft/plugins/weft-local/internal/verification"
	"wefthq.dev/weft/plugins/weft-local/internal/verificationbudget"
)

// VerificationInput captures the project root needed by verification gates.
type VerificationInput struct {
	// Root is the project root directory where go build/test will run.
	Root string

	// PrepareCache is supplied by the managed gate registry, never by evidence.
	PrepareCache gatecache.Provider `json:"-"`
	cache        gatecache.Paths
	report       *consumerReport

	// BaseCommit is the acquisition-pinned comparison commit. Missing bases run all tests.
	BaseCommit string

	// ResultRef is captured and admitted by the managed gate caller.
	ResultRef         *executor.WorkspaceResultRef `json:"-"`
	CheckoutCommonDir string                       `json:"-"`

	// LandingEnv selects an isolated, direct command verdict for coordinator verification.
	LandingEnv    []string `json:"-"`
	LandingPolicy *Policy  `json:"-"`
}

// BuildTestGate checks the project root using its configured commands or the default module commands.
type BuildTestGate struct {
	testRunner func(context.Context, execproc.Spec) execproc.Result
}

var _ gate.Gate[VerificationInput] = (*BuildTestGate)(nil)

func (g *BuildTestGate) Name() string { return "build-test" }

// ErrNotApplicable is returned by Check when there are no checks to run.
var ErrNotApplicable = errors.New("no verification commands declared and no go.mod at the project root")

// Evaluation carries findings and whether the command plan completed.
type Evaluation struct {
	diagnostic         string
	TimeoutSummary     string
	Findings           []gate.Finding
	NotApplicable      bool
	Blocked            bool
	Declared           bool
	CheckSucceeded     bool
	DegradedSummary    string // Nonempty on a shared-failure pass without successful-check evidence.
	DirectFailure      bool
	Evidence           json.RawMessage
	EnvironmentSummary string
	ConsumerSummary    string
	consumerReason     string
}

// Check returns findings and reports ErrNotApplicable when there are no checks.
func (g *BuildTestGate) Check(ctx context.Context, input VerificationInput) ([]gate.Finding, error) {
	evaluation, err := g.Evaluate(ctx, input)
	if err == nil && evaluation.NotApplicable {
		return nil, ErrNotApplicable
	}
	return evaluation.Findings, err
}

// Evaluate selects and executes the plan for the current workspace.
func (g *BuildTestGate) Evaluate(ctx context.Context, input VerificationInput) (Evaluation, error) {
	evaluation, err := g.evaluate(ctx, input)
	for i := range evaluation.Findings {
		if evaluation.Findings[i].Remedy == nil || !evaluation.Findings[i].Remedy.Valid() {
			root := input.Root
			if root == "" {
				root = "<absolute-root>"
			}
			evaluation.Findings[i].Remedy = remedy.Agent(fmt.Sprintf("weft gate run verification --evidence %s", remedy.Quote(fmt.Sprintf(`{"root":%q}`, root))))
		}
	}
	return evaluation, err
}

func (g *BuildTestGate) evaluate(ctx context.Context, input VerificationInput) (Evaluation, error) {
	if input.Root == "" {
		return Evaluation{}, fmt.Errorf("BuildTestGate: project root is required")
	}
	info, err := os.Stat(input.Root)
	if err != nil {
		return Evaluation{}, fmt.Errorf("inspect project root %s: %w", input.Root, err)
	}
	if !info.IsDir() {
		return Evaluation{}, fmt.Errorf("project root %s is not a directory", input.Root)
	}
	start := verificationbudget.Start(ctx)
	load, stop := context.WithTimeout(ctx, commandTimeout)
	defer stop()
	var policy Policy
	switch {
	case input.LandingEnv != nil && input.LandingPolicy != nil:
		policy = *input.LandingPolicy
	case input.ResultRef != nil:
		policy, err = LoadBoundPolicy(load, input.Root, input.ResultRef.HeadCommit)
	default:
		policy, err = loadVerificationPolicy(input.Root)
	}
	if ctx.Err() != nil {
		return Evaluation{}, ctx.Err()
	}
	if load.Err() != nil && input.LandingEnv == nil {
		return timeoutEvaluation(fmt.Sprintf("Initial policy check timed out after %s", commandTimeout)), nil
	}
	if err != nil {
		if input.LandingEnv == nil {
			return environmentFailure(err)
		}
		return Evaluation{}, err
	}
	if input.LandingEnv != nil {
		return g.evaluateLanding(ctx, input, policy)
	}
	if policy.Consumers != nil {
		input.report = newConsumerReport(policy.Consumers)
	}
	result, err := g.evaluateWindow(ctx, load, input, policy, start)
	if err == nil && input.report != nil {
		err = input.report.finish(&result)
	}
	return result, err
}

func (g *BuildTestGate) evaluateWindow(ctx, load context.Context, input VerificationInput, policy Policy, start time.Time) (Evaluation, error) {
	duration := verificationbudget.Duration(len(policy.Commands), policy.TestTimeout)
	// A tighter authority deadline remains cancellation, never a plan timeout.
	if deadline, ok := ctx.Deadline(); ok && deadline.Before(start.Add(duration)) {
		return g.evaluatePlan(ctx, load, input, policy)
	}
	plan, cancel := context.WithDeadline(ctx, start.Add(duration))
	defer cancel()
	test := policy.TestTimeout
	if test == 0 {
		test = maxTimeout
	}
	plan = context.WithValue(plan, planKey{}, planWindow{start.Add(duration), duration, test})
	result, err := g.evaluatePlan(plan, load, input, policy)
	if ctx.Err() != nil {
		return Evaluation{}, ctx.Err()
	}
	if failure, ok := errors.AsType[*phaseTimeout](err); ok {
		return timeoutEvaluation(failure.Error()), nil
	}
	if plan.Err() != nil {
		return timeoutEvaluation(fmt.Sprintf("Verification evaluation timed out after %s", duration)), nil
	}
	return result, err
}

func (input *VerificationInput) prepareCache(ctx context.Context) error {
	if input.PrepareCache == nil {
		return nil
	}
	if input.ResultRef == nil {
		return errors.New("managed cache requires a workspace result")
	}
	paths, err := input.PrepareCache(ctx, input.Root, input.ResultRef.RepositoryCommonDir)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return &EnvironmentError{Kind: "verification_cache", Item: err.Error()}
	}
	input.cache = paths
	return nil
}

func (g *BuildTestGate) evaluatePlan(ctx, load context.Context, input VerificationInput, policy Policy) (Evaluation, error) {
	if len(policy.Commands) != 0 || policy.qualifiedPrefix() {
		result, err := g.evaluateDeclared(ctx, load, input, policy)
		if err != nil {
			return environmentFailure(err)
		}
		return result, nil
	}
	exists, err := policy.rootModule(input.Root)
	if err != nil {
		return Evaluation{}, err
	}
	if !exists {
		return Evaluation{NotApplicable: true}, ctx.Err()
	}
	if err := input.prepareCache(ctx); err != nil {
		return environmentFailure(err)
	}
	result, _, err := g.evaluateGo(ctx, input, policy, input.cache.Apply(nil, input.Root), nil)
	return result, err
}

func environmentFailure(err error) (Evaluation, error) {
	var failure *EnvironmentError
	if !errors.As(err, &failure) {
		return Evaluation{}, err
	}
	finding := gate.Finding{Severity: "HIGH", Category: failure.Kind, Message: failure.Error(), ActionClass: "HUMAN_DECISION", Recommendation: new("")}
	return Evaluation{diagnostic: environmentDiagnostic(failure.Kind), Blocked: true, Declared: true, Findings: []gate.Finding{finding}}, nil
}

func (g *BuildTestGate) evaluateDeclared(ctx, load context.Context, input VerificationInput, policy Policy) (Evaluation, error) {
	strict := policy.Source == standalonePolicyPath || policy.Environment != nil
	eligible := input.ResultRef != nil && policy.bound
	// Pin both checks to the execution store while receipts identify the retained result.
	var checkout executor.WorkspaceResultRef
	if eligible {
		checkout = *input.ResultRef
		if input.CheckoutCommonDir != "" {
			checkout.RepositoryCommonDir = input.CheckoutCommonDir
		}
		err := checkBoundCheckout(load, input.Root, checkout)
		if load.Err() != nil && ctx.Err() == nil {
			return timeoutEvaluation(fmt.Sprintf("Initial checkout check timed out after %s", commandTimeout)), nil
		}
		if err != nil {
			if strict || isObservationError(err) {
				return Evaluation{}, &PolicyBindingError{Path: policy.Source, Head: input.ResultRef.HeadCommit, Err: err}
			}
			eligible = false
		}
	}
	var commands []ReceiptCommand
	if err := input.prepareCache(ctx); err != nil {
		return Evaluation{}, err
	}
	env := input.cache.Apply(declaredCommandEnvironment(input.Root), input.Root)
	paths, err := policy.Environment.check(ctx, input.Root, env, input.cache)
	if err != nil {
		return Evaluation{}, err
	}
	var build *ReceiptBuild
	if policy.qualifiedPrefix() {
		var evaluation Evaluation
		evaluation, build, err = g.evaluateGo(ctx, input, policy, env, paths)
		if err != nil || !evaluation.CheckSucceeded {
			return evaluation, err
		}
	}
	for index, argv := range policy.Commands {
		if err := reserve(ctx, "declared command", len(policy.Commands)-index+1, 0); err != nil {
			return Evaluation{}, err
		}
		findings, _, raw := executeCommand(ctx, input.Root, commandTimeout, env, paths.binary(argv[0]), argv[1:]...)
		if err := ctx.Err(); err != nil {
			return Evaluation{}, err
		}
		if isObservationError(raw.RunErr) {
			return Evaluation{}, raw.RunErr
		}
		if raw.DeadlineExceeded {
			return timeoutEvaluation(commandTimeoutMessage(policy, fmt.Sprintf("verification.commands[%d]", index), commandTimeout, argv[0], argv[1:])), nil
		}
		rc := raw.ExitCode()
		if len(findings) != 0 {
			if policy.Environment != nil {
				for i := range findings {
					findings[i].Message = fmt.Sprintf("declared command %d failed", index+1)
				}
			}
			if rc > 0 {
				status := fmt.Sprintf("exit status %d", rc)
				if !strings.Contains(findings[0].Message, status) {
					findings[0].Message += " (" + status + ")"
				}
			}
			return Evaluation{diagnostic: "declared command failed", Findings: findings, Declared: true, Blocked: true}, nil
		}
		if eligible {
			commands = append(commands, ReceiptCommand{Argv: argv, RC: new(rc)})
		}
	}
	result := Evaluation{Declared: true, CheckSucceeded: true}
	identity := policy.identity()
	if identity != nil {
		result.EnvironmentSummary = identity.summary()
		if build != nil {
			result.EnvironmentSummary += " (" + build.Selection + ")"
		}
	}
	if eligible {
		if err := reserve(ctx, "final checkout", 1, 0); err != nil {
			return Evaluation{}, err
		}
		final, stop := context.WithTimeout(ctx, commandTimeout)
		defer stop()
		err := checkBoundCheckout(final, input.Root, checkout)
		if err == nil {
			var after Policy
			after, err = LoadBoundPolicy(final, input.Root, input.ResultRef.HeadCommit)
			if err == nil && !reflect.DeepEqual(after, policy) {
				err = errors.New("verification policy changed during evaluation")
			}
		}
		if final.Err() != nil && ctx.Err() == nil {
			return timeoutEvaluation(fmt.Sprintf("Final checkout check timed out after %s", commandTimeout)), nil
		}
		if err != nil {
			if strict || isObservationError(err) || errors.As(err, new(*budgetError)) {
				return Evaluation{}, &PolicyBindingError{Path: policy.Source, Head: input.ResultRef.HeadCommit, Err: err}
			}
			return result, ctx.Err()
		}
		if build != nil {
			result.Evidence, err = marshalReceipt(Receipt{Version: 2, Source: policy.Source, ResultRef: *input.ResultRef, Environment: identity, Build: build})
		} else {
			result.Evidence, err = encodeReceipt(policy.Source, *input.ResultRef, commands, identity)
		}
		if err != nil && strict {
			return Evaluation{}, err
		}
	}
	return result, ctx.Err()
}

// selectTests keeps the candidate and prepared tree on the same package
// selection and timeout rules. An unavailable diff requires the full suite; a
// module outside the workspace refuses before any test process starts.
func selectTests(ctx context.Context, input VerificationInput, policy Policy) ([]string, time.Duration, error) {
	pkgs, err := changedPackages(ctx, input.Root, input.BaseCommit, input.report)
	var failure *EnvironmentError
	if errors.As(err, &failure) {
		return nil, 0, failure
	}
	if input.report != nil && err != nil {
		if ctx.Err() != nil || isObservationError(err) || !drained(ctx) {
			return nil, 0, err
		}
		input.report.selectPaths(nil)
	}
	if err != nil || isFullSuiteSentinel(pkgs) || len(pkgs) >= largeDiffThreshold {
		pkgs = []string{"./..."}
	}
	if len(pkgs) == 0 {
		return nil, 0, nil
	}
	return pkgs, testBudget(policy, isFullSuiteSentinel(pkgs), len(pkgs)), nil
}

// A qualified prefix shares one checked environment across both phases.
// A legacy build inherits the plugin environment with managed cache overrides.
func (g *BuildTestGate) evaluateGo(ctx context.Context, input VerificationInput, policy Policy, env []string, paths resolvedTools) (Evaluation, *ReceiptBuild, error) {
	if err := reserve(ctx, "build", 5, 2); err != nil {
		return Evaluation{}, nil, err
	}
	findings, blocked, build := executeCommand(ctx, input.Root, commandTimeout, env, paths.binary("go"), "build", "./...")
	if err := ctx.Err(); err != nil {
		return Evaluation{}, nil, err
	}
	if isObservationError(build.RunErr) {
		return Evaluation{}, nil, build.RunErr
	}
	if input.report != nil && !drained(ctx) {
		return Evaluation{}, nil, errors.New("verification process drain unconfirmed")
	}
	if build.DeadlineExceeded {
		return timeoutEvaluation(commandTimeoutMessage(policy, "Build", commandTimeout, "go", []string{"build", "./..."})), nil, nil
	}
	if len(findings) > 0 || build.RunErr != nil {
		if input.report != nil && len(findings) == 0 {
			return consumerFailure(input.report.Rules[0], "prerequisite_failed", "preliminary build failed"), nil, nil
		}
		return prefixFailure(policy, "build", build, findings, blocked || input.report != nil), nil, nil
	}
	if err := reserve(ctx, "package selection", 4, 2); err != nil {
		return Evaluation{}, nil, err
	}
	pkgs, timeout, selErr := selectTests(ctx, input, policy)
	if selErr != nil {
		evaluation, failure := environmentFailure(selErr)
		return evaluation, nil, failure
	}
	if err := ctx.Err(); err != nil {
		return Evaluation{}, nil, err
	}
	record := &ReceiptBuild{RC: new(build.ExitCode()), Selection: "no_packages"}
	matched := input.report != nil && input.report.floors > 0
	if input.report != nil {
		input.report.Total = len(pkgs)
		for _, pkg := range pkgs[:min(32, len(pkgs))] {
			input.report.Packages = append(input.report.Packages, pkg[:min(len(pkg), 256)])
		}
	}
	if !matched && len(pkgs) == 0 {
		return Evaluation{CheckSucceeded: true}, record, nil
	}
	if err := reserve(ctx, "candidate tests", 3, 2); err != nil {
		return Evaluation{}, nil, err
	}
	candidate := ctx
	var end time.Time
	if matched {
		var cancel context.CancelFunc
		candidate, cancel = context.WithTimeout(ctx, policy.TestTimeout)
		defer cancel()
		end, _ = candidate.Deadline()
		failure, err := g.runConsumers(candidate, input, policy.Consumers, end)
		if ctx.Err() != nil {
			return Evaluation{}, nil, ctx.Err()
		}
		if err != nil || failure.Blocked {
			return failure, nil, err
		}
		if len(pkgs) == 0 {
			return Evaluation{CheckSucceeded: true}, record, nil
		}
	}
	if len(policy.GoTest) > 0 && !policy.qualifiedPrefix() {
		env = input.cache.Apply(declaredCommandEnvironment(input.Root), input.Root)
	}
	if matched {
		timeout = time.Until(end)
		if timeout <= 0 {
			return timeoutEvaluation("Candidate test budget exhausted"), nil, nil
		}
	}
	name, args := goTestCommand(policy.GoTest, pkgs, timeout)
	raw, result := g.runTestProcess(candidate, input.Root, timeout, env, paths.binary(name), args)
	if err := ctx.Err(); err != nil {
		return Evaluation{}, nil, err
	}
	if executor.ProcessObservationFailure(raw.Err) != nil {
		return Evaluation{}, nil, raw.Err
	}
	if input.report != nil && !drained(ctx) {
		return Evaluation{}, nil, errors.New("verification process drain unconfirmed")
	}
	if result.DeadlineExceeded || (matched && time.Until(end) <= 0) {
		return timeoutEvaluation(commandTimeoutMessage(policy, "Candidate test", timeout, name, args)), nil, nil
	}
	findings, blocked = commandFindings(ctx, result, timeout, name, args)
	if result.RunErr != nil || len(findings) > 0 || raw.Class != execproc.Success || raw.ExitCode != 0 {
		failure := prefixFailure(policy, "test", result, findings, blocked)
		failure, err := g.compareBaseTestFailures(ctx, input, policy, pkgs, env, raw, renderVerificationCommand(name, args), failure)
		if err != nil {
			return Evaluation{}, nil, err
		}
		return failure, nil, ctx.Err()
	}
	record.Selection = "tested"
	record.TestRC = new(raw.ExitCode)
	return Evaluation{CheckSucceeded: true}, record, nil
}

// Classify the output in memory. Keep only phase and status in a
// qualified result, even when a command echoes its environment.
func prefixFailure(policy Policy, phase string, result execcore.ExecResult, findings []gate.Finding, blocked bool) Evaluation {
	diagnostic := phase + " failed"
	if result.StartErr != nil {
		diagnostic = phase + " could not start"
	}
	if !policy.qualifiedPrefix() {
		return Evaluation{diagnostic: diagnostic, Findings: findings, Blocked: blocked}
	}
	if len(findings) == 0 {
		findings = []gate.Finding{{Severity: "HIGH", Category: "environment", ActionClass: "HUMAN_DECISION", Recommendation: new("")}}
	}
	status := "failed"
	switch {
	case result.DeadlineExceeded:
		status = "timed out"
	case result.StartErr != nil:
		status = "could not start"
	case result.ExitCode() > 0:
		status = fmt.Sprintf("failed with exit %d", result.ExitCode())
	}
	for i := range findings {
		findings[i].Message = "Declared " + phase + " " + status
	}
	return Evaluation{diagnostic: diagnostic, Declared: true, Findings: findings, Blocked: true}
}

// evaluateLanding uses the same declared plan and Go package selection, but
// classifies the command's direct outcome before workflow findings are applied.
func (g *BuildTestGate) evaluateLanding(ctx context.Context, input VerificationInput, policy Policy) (Evaluation, error) {
	if len(policy.Commands) == 0 {
		exists, err := policy.rootModule(input.Root)
		if err != nil {
			return Evaluation{}, err
		}
		if !exists {
			return Evaluation{NotApplicable: true}, ctx.Err()
		}
	}
	paths, err := policy.Environment.check(ctx, input.Root, input.LandingEnv, gatecache.Paths{})
	if err != nil {
		return Evaluation{}, err
	}
	run := func(timeout time.Duration, argv []string) (Evaluation, error) {
		raw, _ := g.runTestProcess(ctx, input.Root, timeout, input.LandingEnv, paths.binary(argv[0]), argv[1:])
		switch raw.Class {
		case execproc.Success:
			return Evaluation{CheckSucceeded: true}, nil
		case execproc.ExitError:
			if raw.ExitCode > 0 {
				return Evaluation{DirectFailure: true}, nil
			}
		}
		return Evaluation{}, errors.New("verification command did not produce an evaluated exit")
	}
	if len(policy.Commands) != 0 {
		for _, argv := range policy.Commands {
			result, err := run(commandTimeout, argv)
			if err != nil || !result.CheckSucceeded {
				return result, err
			}
		}
		return Evaluation{CheckSucceeded: true, Declared: true}, nil
	}
	built, err := run(commandTimeout, []string{"go", "build", "./..."})
	if err != nil || !built.CheckSucceeded {
		return built, err
	}
	pkgs, timeout, selErr := selectTests(ctx, input, policy)
	if selErr != nil {
		return environmentFailure(selErr)
	}
	if err := ctx.Err(); err != nil {
		return Evaluation{}, err
	}
	if len(pkgs) == 0 {
		return built, nil
	}
	name, args := goTestCommand(policy.GoTest, pkgs, timeout)
	return run(timeout, append([]string{name}, args...))
}

// All verification commands need group cancellation, including build and ordered commands.
func (g *BuildTestGate) runTestProcess(ctx context.Context, dir string, timeout time.Duration, env []string, name string, args []string) (execproc.Result, execcore.ExecResult) {
	return runProcess(ctx, g.testRunner, dir, timeout, env, name, args)
}
func runProcess(ctx context.Context, run func(context.Context, execproc.Spec) execproc.Result, dir string, timeout time.Duration, env []string, name string, args []string) (execproc.Result, execcore.ExecResult) {
	if run == nil {
		run = runChecked
	}
	raw := run(ctx, execproc.Spec{
		Dir: dir, Binary: name, Args: args, Env: env, ReplaceEnv: env != nil,
		Timeout: timeout, WaitDelay: execproc.CLIWaitDelay,
	})
	result := execcore.ExecResult{
		Stdout: raw.Stdout, Stderr: raw.Stderr, Duration: raw.Duration, RunErr: raw.Err,
		DeadlineExceeded: raw.Class == execproc.Timeout || errors.Is(raw.Err, context.DeadlineExceeded),
	}
	if raw.Class == execproc.StartError {
		result.StartErr = raw.Err
	}
	return raw, result
}

func executeCommand(ctx context.Context, dir string, timeout time.Duration, env []string, name string, args ...string) ([]gate.Finding, bool, execcore.ExecResult) {
	_, res := runProcess(ctx, nil, dir, timeout, env, name, args)
	findings, blocked := commandFindings(ctx, res, timeout, name, args)
	return findings, blocked, res
}

func commandFindings(ctx context.Context, res execcore.ExecResult, limit time.Duration, name string, args []string) ([]gate.Finding, bool) {
	if res.RunErr == nil || ctx.Err() != nil {
		return nil, false
	}
	cmdStr := renderVerificationCommand(name, args)

	if res.DeadlineExceeded {
		return []gate.Finding{{
			Severity:       "INFO",
			Category:       "environment",
			Message:        fmt.Sprintf("command timed out after %s — `%.512s`", limit, cmdStr),
			ActionClass:    "HUMAN_DECISION",
			Recommendation: new(""),
		}}, true
	}
	if res.StartErr != nil {
		return []gate.Finding{{
			Severity:       "INFO",
			Category:       "environment",
			Message:        fmt.Sprintf("`%s` could not start: %v", cmdStr, res.StartErr),
			ActionClass:    "HUMAN_DECISION",
			Recommendation: new(""),
		}}, true
	}

	// Combine stdout + stderr for classification + reporting.
	//
	// The old code preferred stderr and DISCARDED stdout when stderr was
	// non-empty. `go test` prints failure details (`--- FAIL: ...`, the
	// assertion text on `_test.go:N` lines) to stdout, while Go's toolchain
	// prints dep-download notices and deprecation warnings to stderr.
	// Reporting stderr-only therefore hid the FAIL details behind
	// stream noise — neither the classifier nor the agent saw the real
	// problem.
	//
	// We render stderr first with a `--- stderr ---` marker so it
	// stays visible in the agent-facing message, then append the
	// stdout body. The classifier then operates on the combined log.
	fullOutput := combineOutputs(res.Stdout, res.Stderr)

	// The old code truncated `output` to 2000 chars BEFORE running
	// classifyFailures. A test that failed near the end of a long log
	// was invisible to the classifier. We now classify on the full
	// output and only truncate the final `message` string that ships
	// to the gate caller.
	envCount, codeCount := classifyFailures(fullOutput)
	truncated := truncateOutput(fullOutput, 2000)
	if strings.TrimSpace(truncated) == "" {
		truncated = res.RunErr.Error()
	}

	var findings []gate.Finding
	if envCount > 0 {
		// Environment-classified failures (sandbox-blocked sockets, DNS
		// disabled, network unreachable) cannot be resolved by the
		// auto-fix revision loop — the code is fine; the executor's
		// environment is the constraint. HUMAN_DECISION routes through
		// gate_runner's KB-resolution path so the operator can either
		// accept the constraint (re-run elsewhere) or attach a prior KB
		// resolution; AUTO_FIX would have told the engine to rewrite the
		// test, which is the wrong remediation.
		findings = append(findings, gate.Finding{
			Severity:       "INFO",
			Category:       "environment",
			Message:        fmt.Sprintf("`%s`: %d test failure(s) due to environment constraints (sandbox/network) — not code errors", cmdStr, envCount),
			ActionClass:    "HUMAN_DECISION",
			Recommendation: new(""),
		})
	}
	if codeCount > 0 {
		findings = append(findings, gate.Finding{
			Severity:       "CRITICAL",
			Category:       "correctness",
			Message:        fmt.Sprintf("`%s` failed:\n%s", cmdStr, truncated),
			ActionClass:    "AUTO_FIX",
			Recommendation: new(""),
		})
	}
	// If we detected failures but couldn't classify any, treat as CRITICAL.
	if len(findings) == 0 {
		findings = append(findings, gate.Finding{
			Severity:       "CRITICAL",
			Category:       "correctness",
			Message:        fmt.Sprintf("`%s` failed:\n%s", cmdStr, truncated),
			ActionClass:    "AUTO_FIX",
			Recommendation: new(""),
		})
	}
	return findings, false
}

func renderVerificationCommand(name string, args []string) string {
	argv := make([]string, 0, 1+len(args))
	for _, arg := range append([]string{name}, args...) {
		if arg == "" || strings.ContainsAny(arg, " \t\r\n\"'\\`$;|&<>*?{}[]") {
			arg = strconv.Quote(arg)
		}
		argv = append(argv, arg)
	}
	return strings.Join(argv, " ")
}
