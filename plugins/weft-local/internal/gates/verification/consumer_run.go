package verification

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
	gate "wefthq.dev/weft/plugins/weft-local/internal/review"
)

func consumerTarget(root, pkg string) string {
	dir, err := os.OpenRoot(root)
	if err != nil {
		return "consumer_invalid_target"
	}
	defer func() { _ = dir.Close() }()
	path := ""
	for _, segment := range strings.Split(pkg[2:], "/") {
		path = filepath.Join(path, segment)
		info, err := dir.Lstat(path)
		if err != nil || !info.IsDir() {
			return "consumer_invalid_target"
		}
	}
	m := newSelectionModules(root)
	if !m.loadWork() {
		return "consumer_invalid_target"
	}
	owner, err := m.owner(filepath.ToSlash(path), false)
	if err != nil {
		return "consumer_invalid_target"
	}
	if owner != "." {
		return moduleOutsideWorkspaceKind
	}
	return ""
}

func consumerFailure(row *consumerRow, reason, detail string) Evaluation {
	action := "AUTO_FIX"
	switch reason {
	case "consumer_budget_insufficient", "consumer_start_failed", "consumer_invalid_target", moduleOutsideWorkspaceKind:
		action = "HUMAN_DECISION"
	}
	row.Reason, row.Result = reason, "failed"
	if row.State == "" {
		row.State = "failed"
	}
	label := row.Package + " " + reason
	f := gate.Finding{Severity: "HIGH", Category: reason, Message: label, ActionClass: action, Recommendation: new("")}
	if detail != "" {
		f.Message += " " + detail
	}
	failure := Evaluation{Blocked: true, diagnostic: label, Findings: []gate.Finding{f}}
	if reason == "consumer_failed" {
		failure.consumerReason = label
	}
	return failure
}

// Reserve all outstanding test floors during each build. Release the
// current floor only when that test is admitted.
func (g *BuildTestGate) runConsumers(ctx context.Context, input VerificationInput, spec *consumerPolicySpec, end time.Time) (Evaluation, error) {
	report := input.report
	floors := report.floors
	env := append(input.cache.Apply(declaredCommandEnvironment(input.Root), input.Root), "GOENV=off", "GOFLAGS=")
	for _, row := range report.Rules {
		if !row.Selected {
			continue
		}
		for _, phase := range []string{"build", "test"} {
			if err := context.Cause(ctx); err != nil && !errors.Is(err, context.DeadlineExceeded) {
				return Evaluation{}, err
			}
			if reason := consumerTarget(input.Root, row.Package); reason != "" {
				return consumerFailure(row, reason, phase), nil
			}
			failure, err := g.consumerPhase(ctx, input, spec, env, row, phase, end, floors)
			if phase == "test" {
				floors -= row.rule.Minimum
			}
			if failure.Blocked || err != nil {
				return failure, err
			}
		}
	}
	return Evaluation{}, nil
}

func (g *BuildTestGate) consumerPhase(ctx context.Context, input VerificationInput, spec *consumerPolicySpec, env []string, row *consumerRow, phase string, end time.Time, floors time.Duration) (Evaluation, error) {
	// Set up the stream before calculating the final launch allowance.
	reserved := floors
	argv := spec.Build
	proc := execproc.Spec{Dir: input.Root, Env: env, ReplaceEnv: true, WaitDelay: execproc.CLIWaitDelay}
	var events *consumerEvents
	if phase == "test" {
		reserved -= row.rule.Minimum
		events = newConsumerEvents(row.Run)
		proc.StdoutTee = events
	}
	run := g.testRunner
	if run == nil {
		run = runChecked
	}
	left := time.Until(end)
	if left < floors || phase == "build" && left == floors {
		row.State = "skipped"
		return consumerFailure(row, "consumer_budget_insufficient", fmt.Sprintf("before %s need %s remaining %s", phase, floors, left)), nil
	}
	proc.Timeout = left - reserved
	if phase == "test" {
		argv = []string{"go", "test", "-json", "-count=1", "-p=1", "-parallel=1", "-timeout=" + goTestPerBinaryTimeout(proc.Timeout).String()}
		if row.Run != "" {
			argv = append(argv, "-run="+row.Run)
		}
		argv = append(argv, row.Package)
	}
	command := slices.Concat(spec.Launcher, argv)
	proc.Binary, proc.Args = command[0], command[1:]
	raw := run(ctx, proc)
	if executor.ProcessObservationFailure(raw.Err) != nil {
		return Evaluation{}, raw.Err
	}
	if !drained(ctx) {
		return Evaluation{}, errors.New("verification process drain unconfirmed")
	}
	input.report.sequence++
	event := consumerEvent{Sequence: input.report.sequence, Phase: phase, Elapsed: raw.Duration, Remaining: max(0, time.Until(end)), Result: "pass"}
	if raw.Class == execproc.Success || raw.Class == execproc.ExitError {
		event.Exit = new(raw.ExitCode)
	}
	expired := raw.Class == execproc.Timeout || !time.Now().Before(end.Add(-reserved))
	failed := raw.Class != execproc.Success || raw.ExitCode != 0 || raw.Err != nil
	reason := ""
	switch {
	case phase == "build":
		if expired || failed {
			reason = "consumer_build_failed"
		}
	case raw.Class == execproc.StartError:
		reason = "consumer_start_failed"
	default:
		row.State = "ran"
		event.Passed = events.passed
		switch {
		case expired:
			reason = "consumer_timeout"
		case failed:
			reason = "consumer_failed"
		default:
			reason = events.outcome()
		}
	}
	if reason != "" {
		event.Result = reason
	}
	row.Events = append(row.Events, event)
	if reason != "" {
		detail := phase
		if reason == "consumer_failed" {
			detail += fmt.Sprintf(" %.4096s %.1024s", raw.Stdout, raw.Stderr)
		}
		return consumerFailure(row, reason, detail), nil
	}
	if phase == "test" {
		row.Result = "pass"
	}
	return Evaluation{}, nil
}
