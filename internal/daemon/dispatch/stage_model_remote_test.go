//go:build unix

package dispatch_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	"wefthq.dev/weft/internal/daemon/runstate"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/codex"
	"wefthq.dev/weft/internal/executor/executortest"
	"wefthq.dev/weft/internal/process"
)

const remoteModelWorkflow = `process: {name: remote-model}
initial: compose
states:
 - {name: compose, executor_action: compose, execution: {}}
 - {name: done, terminal: true, terminal_kind: success}
transitions:
 - {from: compose, to: [done]}
`

// This is a composed remote-queue fixture, not a live remote fleet. The real
// dispatch preparation admits an omitted executor. Current guarded ingress
// refuses submission; independently bind that captured frozen request as an
// older/external provider lease to exercise the production worker and adapter.
func TestRemoteQueueStageModelAtClaim(t *testing.T) {
	for _, tc := range []struct {
		name, model string
		oversize    bool
	}{
		{name: "omitted"},
		{name: "resolved", model: "resolved-model"},
		{name: "oversize", model: "resolved-model", oversize: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			model := tc.model
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			marker := filepath.Join(root, "engine-started")
			binary := filepath.Join(t.TempDir(), "native-fixture")
			script := "#!/bin/sh\nset -eu\ncat >/dev/null\nprintf started > '" + marker + "'\nprintf '%s\\n' '{\"type\":\"thread.started\",\"thread_id\":\"fixture-session\"}'\n"
			workflow := remoteModelWorkflow
			if tc.oversize {
				script += `printf '%s' '{"type":"item.completed","item":{"id":"item_0","type":"command_execution","command":"go test -v ./...","aggregated_output":"'
awk 'BEGIN { for (i = 0; i < 1048576; i++) printf "x" }'
printf '%s\n' '","exit_code":0,"status":"completed"}}' '{"type":"item.completed","item":{"type":"agent_message","text":"pool answer"}}'
`
				workflow += `gate_bindings:
 - {transition: {from: compose, to: done}, gate: inspect, auto: true}
gates: {inspect: {}}
`
			}
			script += "printf '%s\\n' '{\"type\":\"turn.completed\"}'\n"
			executortest.WriteFakeEngine(t, binary, script)
			registry := iexecutor.NewExecutorRegistry()
			registry.RegisterAdapter("codex", codex.NewWorkerAdapterFactory(executor.VerbosityQuiet, func(string) (string, error) { return binary, nil }))
			if err := registry.LoadFromConfig([]iexecutor.ExecutorConfig{{Name: "native", Adapter: "codex", MaxConcurrent: 1}}); err != nil {
				t.Fatal(err)
			}
			// Build the frozen request directly, as an older/external provider
			// lease would carry it. Remote preparation with an omitted executor is
			// now refused (EXECUTOR_REQUIRED) before any effect, so the received-
			// lease boundary is exercised independently of preparation.
			request := dispatch.EnqueueRequest{
				TaskID:         "fixture-task",
				TaskSpec:       []byte(`{"task":{"id":"fixture-task"}}`),
				RequiredEngine: "",
				Workflow:       &dispatch.WorkflowEnqueueSpec{ProcessName: "remote-model", ProcessYAML: workflow, StartState: "compose", TargetState: "done"},
				Contract: daemonproto.EnqueueContract{
					ExecutionSettingsVersion: 1,
					ExecutorDefaults:         registry.ExecutionDefaults(),
					ExecutionTimeout:         "1m",
					RevisionBudget:           10,
					WorkspaceMode:            "worktree",
					Model:                    model,
				},
				Run: executor.RunAdmission{RunID: "fixture-run", Placement: "pool", DispatchedAt: time.Now().UTC()},
			}
			projected, err := dispatch.LocalQueueSpecFromRequest(request)
			if err != nil {
				t.Fatal(err)
			}
			ref := executor.LeaseRef{Token: "fixture-grant", Generation: "epoch"}
			run := executor.RunBinding{RunID: request.Run.RunID, DispatchedAt: request.Run.DispatchedAt, Placement: "pool", Attempt: 1, Lease: ref}
			lease := executor.TaskLease{Run: run, ExecutionID: "fixture-execution", TaskID: request.TaskID, LeaseToken: ref.Token, LeaseGeneration: ref.Generation, LeaseTimeout: time.Minute, RequiredEngine: "native", Contract: projected.Contract, Workflow: projected.Workflow, TaskSpec: projected.TaskSpec}
			sessionDir, err := executor.RetainedSessionDirectory(root, run.RunID)
			if err != nil {
				t.Fatal(err)
			}
			state, err := runstate.NewWriter(runstate.New(filepath.Join(root, ".weft", "daemon.db")), executor.RunStateContext{Run: run, ExecutionID: lease.ExecutionID, ScopeID: root, Subject: executor.RunStateSubject{Owner: "fixture", Store: "fixture", TaskRef: lease.TaskID}, AuthorRef: "fixture-author", Workflow: executor.RunStateWorkflow{Name: "remote-model", SHA256: "fixture-definition"}, SessionDirectory: sessionDir}, executor.MutationAuthorityFunc(func(ctx context.Context, _ executor.RunStateOperation, commit executor.RunStateCommit) error {
				return commit(ctx, func(ctx context.Context) error { return ctx.Err() })
			}), nil)
			if err != nil {
				t.Fatal(err)
			}
			ports := &remoteModelPorts{root: root}
			factory := runcomposition.EngineFactoryFromRegistry(registry)
			config := worker.RunOnceConfig{Reporter: ports, Provisioner: ports, RunStates: state, ExecutionSettingsVersion: 1, EngineFactory: func(name string) (executor.RuntimeEngine, error) { ports.factories++; return factory(name) }}
			if tc.oversize {
				config.Gates = remoteOversizeGate{t: t}
			}
			ctx := executortest.WithForegroundProbe(t.Context())
			observation, err := worker.NewRunOnceExecutor(config).RunOnce(ctx, worker.RunInput{Lease: lease, Authority: ports, RenewalCadence: time.Second, NextSequence: 1, ResultExpectation: "observational"})
			t.Logf("fixture-bound received lease after remote preparation: model=%q outcome=%v reason=%q provision=%d factories=%d terminal=%+v", model, err, ports.reason, ports.provisions, ports.factories, observation.Terminal)
			if model == "" {
				var required *executor.StageModelRequiredError
				if !errors.As(err, &required) || required.State != "compose" || !strings.HasPrefix(ports.reason, `STAGE_MODEL_REQUIRED: stage "compose"`) {
					t.Errorf("want typed claim refusal; late adapter outcome: %v / %s", err, ports.reason)
				}
				if ports.provisions != 0 || ports.factories != 0 {
					t.Errorf("claim refusal followed workspace/engine effect: provision=%d factories=%d", ports.provisions, ports.factories)
				}
				if ports.fails != 1 || ports.completes != 0 || ports.escalations != 0 {
					t.Errorf("not one Fail: %+v", ports)
				}
				if _, e := os.Stat(sessionDir); !os.IsNotExist(e) {
					t.Errorf("native session directory created: %v", e)
				}
				if _, e := os.Stat(marker); !os.IsNotExist(e) {
					t.Errorf("engine started: %v", e)
				}
			} else {
				if err != nil || ports.completes != 1 || ports.provisions != 1 || ports.factories != 1 {
					t.Fatalf("admitted control changed: %v ports=%+v", err, ports)
				}
				if _, e := os.Stat(marker); e != nil {
					t.Fatalf("process witness missed positive: %v", e)
				}
				if tc.oversize {
					if len(ports.gates) != 1 || ports.gates[0].GateName != "inspect" || ports.gates[0].Outcome != executor.GateEvaluationOutcomePassed ||
						!observation.Terminal.Confirmed || observation.Terminal.Kind != executor.TerminalReportComplete {
						t.Fatalf("pool did not record a pass and Complete: gates=%+v terminal=%+v", ports.gates, observation.Terminal)
					}
					var notes int
					for _, receipt := range observation.Events {
						if receipt.Event != nil && receipt.Event.Kind == "native_stdout_omission" && receipt.Accepted {
							notes++
						}
					}
					if notes != 1 {
						t.Fatalf("pool recorded %d omission notes, want 1", notes)
					}
				}
			}
		})
	}
}

type remoteModelPorts struct {
	root, reason                                         string
	provisions, factories, fails, completes, escalations int
	gates                                                []executor.GateEvaluationRecord
}

type remoteOversizeGate struct{ t *testing.T }

func (g remoteOversizeGate) RunGates(_ context.Context, names []string, output gate.StageOutput) (*gate.RunResult, error) {
	input, ok := output.Data.(worker.WorkflowGateInput)
	if !ok || input.Artifact != "pool answer" || len(names) != 1 || names[0] != "inspect" {
		g.t.Errorf("gate received names=%v data=%+v", names, output.Data)
	}
	return &gate.RunResult{Accepted: true, Results: []gate.GateResult{{GateName: "inspect", Passed: true}}}, nil
}

func (p *remoteModelPorts) RecordGateEvaluation(_ context.Context, record executor.GateEvaluationRecord) error {
	p.gates = append(p.gates, record)
	return nil
}

func (*remoteModelPorts) LeaseTask(context.Context) (*executor.TaskLease, error) {
	return nil, executor.ErrNoTasks
}
func (*remoteModelPorts) RenewLease(_ context.Context, ref executor.LeaseRef) (worker.LeaseRenewal, error) {
	now := time.Now().UTC()
	return worker.LeaseRenewal{Lease: ref, ServerTime: now, ExpiresAt: now.Add(time.Minute)}, nil
}
func (p *remoteModelPorts) Provision(context.Context, executor.ProvisionOpts) (*executor.Workspace, error) {
	p.provisions++
	return &executor.Workspace{RootDir: p.root}, nil
}
func (*remoteModelPorts) Cleanup(context.Context, *executor.Workspace) error  { return nil }
func (*remoteModelPorts) AckTask(context.Context, string) error               { return nil }
func (*remoteModelPorts) Progress(context.Context, string, int, string) error { return nil }
func (*remoteModelPorts) EnterWorkflowState(context.Context, string, string, string) error {
	return nil
}
func (p *remoteModelPorts) Fail(_ context.Context, _, reason string) error {
	p.reason = reason
	p.fails++
	return nil
}
func (p *remoteModelPorts) Complete(context.Context, string, executor.RunResult) error {
	p.completes++
	return nil
}
func (p *remoteModelPorts) Escalate(context.Context, string, executor.EscalationEvent) error {
	p.escalations++
	return nil
}

func TestLocalPoolStageModelDispatchRefusal(t *testing.T) {
	registry := iexecutor.NewExecutorRegistry()
	registry.RegisterAdapter("codex", codex.NewWorkerAdapterFactory(executor.VerbosityQuiet, func(string) (string, error) { return "/fixture/not-launched", nil }))
	if err := registry.LoadFromConfig([]iexecutor.ExecutorConfig{{Name: "native", Adapter: "codex", MaxConcurrent: 1}}); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	resolver, err := process.NewProcessResolver(t.Context(), root, process.NewProcessProviderFromMap(map[string][]byte{"remote-model": []byte(remoteModelWorkflow)}))
	if err != nil {
		t.Fatal(err)
	}
	c := &collaborators{}
	deps := dispatch.Deps{ProjectRoot: root, Registry: registry, ProcessResolver: resolver, LocalEnqueuer: capablePoolEnqueuer{c}, WorkSessionBeginner: c, TaskCreator: poolExecutionTaskCreator{c}}
	p, err := dispatch.NewService(deps).PrepareEnqueue(t.Context(), dispatch.EnqueueInput{Prompt: "fixture", ProjectID: "project", Workflow: "remote-model"}, dispatch.ConfigSnapshot{ExecutorDefaults: registry.ExecutionDefaults()})
	var required *executor.StageModelRequiredError
	if p != nil || !errors.As(err, &required) || required.State != "compose" || len(c.effects) != 0 || len(c.requests) != 0 {
		t.Fatalf("local omitted executor lost dispatch refusal: %v effects=%v", err, c.effects)
	}
}
