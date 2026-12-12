//go:build darwin || linux

package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	"wefthq.dev/weft/internal/executor/executortest"
)

// This fixture deliberately uses only the pre-execution-settings APIs.
func TestLegacyEngineWorkflowTwoOpaqueWorkStates(t *testing.T) {
	for _, model := range []string{"", "fixture:high"} {
		t.Run("model="+model, func(t *testing.T) {
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			binary := filepath.Join(root, "fixture-engine")
			script := `#!/bin/sh
set -eu
n=0
[ ! -f "${0%/*}/count" ] || n=$(cat "${0%/*}/count")
n=$((n + 1))
printf '%s' "$n" > "${0%/*}/count"
printf '%s\000' "$@" > "${0%/*}/argv.$n"
pwd -P > "${0%/*}/cwd.$n"
cat > "${0%/*}/stdin.$n"
` + executortest.PiStreamScript(executortest.PiSuccess("fixture complete"))
			if err := os.WriteFile(binary, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", root)
			previous := engineLookPath
			engineLookPath = func(string) (string, error) { return binary, nil }
			t.Cleanup(func() { engineLookPath = previous })
			cfg := &daemon.Config{Executors: []daemon.ExecutorDefinition{{Name: "fixture", Adapter: "pi", Model: model, MaxConcurrent: 1}}}
			// Pin permissions independently of the daemon's default setting.
			skip := false
			cfg.Worker.SkipPermissions = &skip
			factory := buildEngineFactoryFromRegistry(mustWorkerRegistry(t, cfg, root, executor.VerbosityQuiet))
			reporter := &legacyWorkflowReporter{}
			provisioner := &legacyWorkflowProvisioner{root: root}
			caps := runcomposition.Capabilities{Prompts: worker.DefaultPromptContextExtractor()}
			runner := caps.Workflow(reporter, factory, provisioner)
			lease := executor.TaskLease{TaskID: "fixture", LeaseToken: "fixture-token", RequiredEngine: "fixture", TaskSpec: []byte(`{"task":{"id":"fixture","title":"Fixture","description":"- fixture prompt"}}`), Workflow: &executor.WorkflowSpec{ProcessName: "opaque-fixture", StartState: "alpha", TargetState: "omega", ProcessYAML: legacyOpaqueWorkflow}}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if err := runner.RunWorkflow(ctx, &lease); err != nil {
				t.Fatal(err)
			}
			if reporter.complete != 1 || provisioner.cleaned != 1 {
				t.Fatalf("complete=%d cleanup=%d; want one each", reporter.complete, provisioner.cleaned)
			}
			if want := []string{"alpha", "beta", "omega"}; !reflect.DeepEqual(reporter.states, want) {
				t.Fatalf("states=%v; want %v", reporter.states, want)
			}
			read := func(name string) string {
				data, err := os.ReadFile(filepath.Join(root, name))
				if err != nil {
					t.Fatal(err)
				}
				return string(data)
			}
			if got := read("count"); got != "2" {
				t.Fatalf("invocations=%q; want 2", got)
			}
			const framing = "# Task: Fixture\n\nSCOPE: You are assigned to ONE task only. Complete ONLY this task. Do NOT work on other tasks in this release or related tasks you discover. If you identify adjacent work that should be done, note it in your output but do NOT implement it.\n\nAssigned Task ID: fixture\nAssigned Task Title: Fixture\n\n"
			for i, step := range []string{"First opaque step.", "Second opaque step."} {
				n := i + 1
				args := strings.Split(strings.TrimSuffix(read(fmt.Sprintf("argv.%d", n)), "\x00"), "\x00")
				head := []string{"--mode", "json"}
				if model != "" {
					head = append(head, "--model", "fixture:high")
				}
				head = append(head, "--")
				body := framing + step + "\n\n---\n\n- fixture prompt"
				if len(args) != len(head)+1 {
					t.Fatalf("state %d argv len=%d; want %d: %#v", n, len(args), len(head)+1, args)
				}
				if !reflect.DeepEqual(args[:len(head)], head) {
					t.Errorf("state %d argv head=%#v; want %#v", n, args[:len(head)], head)
				}
				assertLimitsTail(t, n, args[len(head)], body)
				if got := read(fmt.Sprintf("stdin.%d", n)); got != "" {
					t.Errorf("state %d stdin=%q; want empty", n, got)
				}
				if got := read(fmt.Sprintf("cwd.%d", n)); got != root+"\n" {
					t.Errorf("state %d cwd=%q; want %q", n, got, root+"\n")
				}
			}
		})
	}
}

// assertLimitsTail asserts that prompt is body followed by exactly one
// runner-limits block, and that the deadline line has the fixed prefix and
// suffix around a well-formed RFC3339 deadline and a non-negative minute count.
// The run is capped by the context deadline, so the block is expected here; its
// absolute deadline and minutes remaining are render-time dependent and are not
// pinned.
func assertLimitsTail(t *testing.T, state int, prompt, body string) {
	t.Helper()
	tail, ok := strings.CutPrefix(prompt, body+"\n\n## Limits\n- This attempt's deadline: ")
	if !ok {
		t.Fatalf("state %d prompt is not the body plus one limits block:\n%q", state, prompt)
	}
	deadline, rest, ok := strings.Cut(tail, " (about ")
	if !ok {
		t.Fatalf("state %d limits line lacks the minutes prefix:\n%q", state, prompt)
	}
	if _, err := time.Parse(time.RFC3339, deadline); err != nil {
		t.Fatalf("state %d deadline %q is not RFC3339: %v", state, deadline, err)
	}
	minutes, ok := strings.CutSuffix(rest, " min remaining at prompt time; the runner stops this attempt then)\n")
	if !ok || minutes == "" {
		t.Fatalf("state %d limits line lacks the fixed suffix:\n%q", state, prompt)
	}
	for _, r := range minutes {
		if r < '0' || r > '9' {
			t.Fatalf("state %d minute count %q is not a non-negative integer", state, minutes)
		}
	}
	if n := strings.Count(prompt, "## Limits"); n != 1 {
		t.Fatalf("state %d prompt has %d limits blocks; want 1", state, n)
	}
}

const legacyOpaqueWorkflow = `
process:
  name: opaque-fixture
  version: "1.0"
initial: alpha
states:
  - name: alpha
    executor_action: alpha-work
    prompt_template: First opaque step.
  - name: beta
    executor_action: beta-work
    prompt_template: Second opaque step.
  - name: omega
    terminal: true
    terminal_kind: success
transitions:
  - from: alpha
    to: [beta]
  - from: beta
    to: [omega]
`

type legacyWorkflowReporter struct {
	states   []string
	complete int
}

func (*legacyWorkflowReporter) AckTask(context.Context, string) error               { return nil }
func (*legacyWorkflowReporter) Progress(context.Context, string, int, string) error { return nil }
func (r *legacyWorkflowReporter) Complete(context.Context, string, executor.RunResult) error {
	r.complete++
	return nil
}
func (*legacyWorkflowReporter) Fail(_ context.Context, _ string, reason string) error {
	return fmt.Errorf("unexpected failure: %s", reason)
}
func (*legacyWorkflowReporter) Escalate(_ context.Context, _ string, event executor.EscalationEvent) error {
	return fmt.Errorf("unexpected escalation: %+v", event)
}
func (r *legacyWorkflowReporter) EnterWorkflowState(_ context.Context, _, _ string, state string) error {
	r.states = append(r.states, state)
	return nil
}

type legacyWorkflowProvisioner struct {
	root    string
	cleaned int
}

func (p *legacyWorkflowProvisioner) Provision(context.Context, executor.ProvisionOpts) (*executor.Workspace, error) {
	return &executor.Workspace{ID: "fixture", RootDir: p.root, TaskID: "fixture"}, nil
}
func (p *legacyWorkflowProvisioner) Cleanup(context.Context, *executor.Workspace) error {
	p.cleaned++
	return nil
}
