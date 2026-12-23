//go:build weft_lint_dispatch && (darwin || linux)

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/testutil/gitfixture"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/internal/worker/runtimepath"
	"wefthq.dev/weft/plugins/weft-local/runtimegates"
)

// This opt-in integration check dispatches committed HEAD, including a full
// build and length scan. The inner go test never inherits this build tag.
// Use a process-observable host with the verified linter and support evidence
// provisioned in XDG_CACHE_HOME. No installed agent or remote is involved.
func TestAdhocLintRevision(t *testing.T) {
	source := repoRoot(t)
	root := t.TempDir()
	gitfixture.Init(t, root, gitfixture.InitOptions{})
	git := func(args ...string) string { return gitfixture.Run(t, root, args...) }
	git("config", "core.hooksPath", os.DevNull)
	objects := gitfixture.Run(t, source, "rev-parse", "--path-format=absolute", "--git-path", "objects")
	writeFixture(t, filepath.Join(root, ".git/objects/info/alternates"), objects+"\n", 0600)
	head := gitfixture.Run(t, source, "rev-parse", "HEAD")
	git("reset", "--hard", head)
	// Exercise only the verification edge. Take its policy verbatim from HEAD.
	path := filepath.Join(root, ".weft/process.yaml")
	_, policy, ok := strings.Cut(fixtureData(t, path), "\nverification: ")
	if !ok || !strings.Contains(policy, "-tags=weft_repo_lint") {
		t.Fatal("no generated lint declaration at HEAD")
	}
	writeFixture(t, path, `process: {name: lint-fixture}
initial: work
states:
 - {name: work, executor_action: implement, prompt_template: "fixture"}
 - {name: done, terminal: true, terminal_kind: success}
transitions:
 - {from: work, to: [done]}
gate_bindings:
 - {transition: {from: work, to: done}, gate: verification, auto: true}
gates: {verification: {}}
verification: `+policy, 0600)
	git("commit", "-qam", "fixture workflow")
	resolver, err := process.NewProcessResolver(t.Context(), root, nil)
	if err != nil {
		t.Fatal(err)
	}
	probe := &lintDispatch{t: t}
	a := &dispatch.AdhocDeps{
		RuntimeInputs: runtimepath.Capture(),
		Capabilities:  runcomposition.Capabilities{Gates: probe, Prompts: worker.DefaultPromptContextExtractor()},
		EngineFactory: func(string) (executor.RuntimeEngine, error) { return probe, nil },
		GateNames:     []string{"verification"},
		LeaseTiming:   &dispatch.AdhocLeaseTiming{TTL: time.Minute, RenewalCadence: 10 * time.Second},
	}
	service := dispatch.NewService(dispatch.Deps{ProjectRoot: root, ProcessResolver: resolver, Adhoc: a})
	out, err := service.Dispatch(t.Context(), dispatch.DispatchInput{Placement: "adhoc", EnqueueInput: dispatch.EnqueueInput{Prompt: "fixture", Executor: "fixture"}})
	if err != nil || out.Result == nil || out.Observation == nil || !out.Observation.Terminal.Confirmed || probe.evaluations != 2 {
		t.Fatalf("want confirmed red then green, evaluations=%d err=%v", probe.evaluations, err)
	}
}

type lintDispatch struct {
	t           *testing.T
	evaluations int
}

func (p *lintDispatch) Execute(ctx context.Context, l executor.TaskLease, w *executor.Workspace) (gate.StageOutput, error) {
	p.t.Logf("run %s base %s", l.Run.RunID, w.ManagedIdentity.BaseCommit)
	call := "fixtureError(); return nil"
	if p.evaluations == 1 {
		call = "return fixtureError()"
	}
	const file = "tools/verification-go-test/seed.go"
	body := "package main\nfunc fixtureError() error { return nil }\nfunc FixtureCall() error { " + call + " }\n"
	if err := os.WriteFile(filepath.Join(w.RootDir, file), []byte(body), 0600); err != nil {
		return gate.StageOutput{}, err
	}
	for _, args := range [][]string{{"config", "--get", "core.hooksPath"}, {"add", file}, {"commit", "-qm", "fixture"}} {
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = w.RootDir
		b, err := cmd.CombinedOutput()
		if err != nil || args[0] == "config" && strings.TrimSpace(string(b)) != os.DevNull {
			return gate.StageOutput{}, fmt.Errorf("engine git %v: %v %s", args, err, b)
		}
	}
	return gate.StageOutput{Stage: "work", Data: "fixture committed"}, nil
}

func (p *lintDispatch) RunGates(ctx context.Context, names []string, o gate.StageOutput) (*gate.RunResult, error) {
	in := o.Data.(worker.WorkflowGateInput)
	if !in.WorkspaceManaged || in.WorkspaceSnapshot == nil || len(names) != 1 || names[0] != "verification" {
		return nil, errors.New("expected managed verification")
	}
	start := time.Now()
	result, err := runtimegates.NewVerificationGateRunner(in.Root).RunLocal(ctx, names[0], o)
	if err != nil {
		return nil, err
	}
	p.t.Logf("verification took %v, passed=%v diagnostic=%s violations=%v", time.Since(start), result.Passed, result.Diagnostic, result.Violations)
	switch p.evaluations {
	case 0:
		if result.Passed || !strings.Contains(result.Diagnostic, "TestRepositoryLintErrcheckUncheckedError") || !strings.Contains(fmt.Sprint(result.Violations), "seed.go:3:40: errcheck") {
			return nil, errors.New("expected seeded errcheck rejection")
		}
	case 1:
		if !result.Passed || result.EvaluationSkipped || result.NotApplicable {
			return nil, errors.New("expected evaluated pass after correction")
		}
	default:
		return nil, errors.New("unexpected verification retry")
	}
	p.evaluations++
	out := &gate.RunResult{Accepted: true}
	out.Merge(*result)
	return out, nil
}
