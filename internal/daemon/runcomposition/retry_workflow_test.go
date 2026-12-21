//go:build unix

package runcomposition_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	"wefthq.dev/weft/internal/plugin"
)

func TestAdhocWorkflowHonoursPluginRetryPolicy(t *testing.T) {
	caps, daemon := retryWorkflowCapabilities(t)
	source := &retryWorkflowSource{}
	engine := &retryWorkflowEngine{}
	runner := caps.Workflow(source, func(string) (executor.RuntimeEngine, error) { return engine, nil }, &executionProvisioner{root: t.TempDir()})
	lease := retryWorkflowLease()
	lease.Run.Placement = "adhoc"
	err := runner.RunWorkflow(executor.WithDiagnosticSanitizer(t.Context(), func(s string) string { return s }), &lease)
	var handled *executor.HandledRunError
	if !errors.As(err, &handled) {
		t.Fatalf("RunWorkflow = %v, want a handled escalation", err)
	}
	assertRetryWorkflowHumanDecision(t, source, engine, daemon)
}

func TestPoolWorkflowHonoursPluginRetryPolicy(t *testing.T) {
	caps, daemon := retryWorkflowCapabilities(t)
	// The in-memory engine starts no native process to observe.
	caps.ProcessObserverFactory = nil
	lease := retryWorkflowLease()
	lease.ExecutionID = "fixture-execution"
	lease.LeaseToken = "private-test-lease-token"
	lease.LeaseGeneration = "fixture-generation"
	lease.LeaseTimeout = time.Minute
	lease.Run = executor.RunBinding{
		RunID: "fixture-run", Attempt: 1, DispatchedAt: time.Now().UTC(), Placement: "pool",
		Lease: executor.LeaseRef{Token: lease.LeaseToken, Generation: lease.LeaseGeneration},
	}
	ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
	defer stop()
	leaser := &retryWorkflowLeaser{lease: &lease, stop: stop}
	source := &retryWorkflowSource{}
	engine := &retryWorkflowEngine{}
	loop := worker.NewWorkerLoop(leaser, source, leaser, func(string) (executor.RuntimeEngine, error) { return engine, nil },
		&executionProvisioner{root: t.TempDir()}, caps.GateRunner(), worker.WorkerIdentity{WorkerID: "fixture-worker"},
		1, time.Millisecond, time.Millisecond)
	caps.ConfigurePool(loop)
	if err := loop.Run(executor.WithDiagnosticSanitizer(ctx, func(s string) string { return s })); err != nil || ctx.Err() != context.Canceled {
		t.Fatalf("WorkerLoop.Run = %v, context = %v, want shutdown after the only lease", err, ctx.Err())
	}
	assertRetryWorkflowHumanDecision(t, source, engine, daemon)
}

func retryWorkflowLease() executor.TaskLease {
	const workflow = `process: {name: fixture}
initial: work
states:
 - {name: work, executor_action: execute}
 - {name: done, terminal: true, terminal_kind: success}
 - {name: paused, escalation_handler: escalated}
transitions:
 - {from: work, to: [done, paused]}
gate_bindings:
 - {transition: {from: work, to: done}, gate: verification, auto: true}
gates: {verification: {}}
`
	return executor.TaskLease{
		TaskID: "fixture", LeaseToken: "fixture", RequiredEngine: "fixture", TaskSpec: json.RawMessage(`{"task":{"id":"fixture"}}`),
		Contract: executor.TaskContract{RevisionBudget: 2},
		Workflow: &executor.WorkflowSpec{ProcessYAML: workflow, StartState: "work", TargetState: "done"},
	}
}

func retryWorkflowCapabilities(t *testing.T) (runcomposition.Capabilities, *humanDecisionDaemon) {
	t.Helper()
	daemon := &humanDecisionDaemon{}
	manager := plugin.NewPluginManager()
	manager.InsertTestPlugin("fixture", &plugin.ManagedPlugin{
		Discovered: plugin.DiscoveredPlugin{Manifest: &plugin.Manifest{Name: "fixture"}, Source: plugin.SourceProject},
		State:      plugin.StateActive, ActiveComps: map[string]bool{"daemon": true}, Transport: daemon,
	})
	t.Cleanup(func() { _ = manager.Close() })
	caps := runcomposition.NewCapabilities(plugin.NewComponentRouter(manager))
	caps.Gates = humanDecisionGate{}
	caps.GateContexts = nil
	return caps, daemon
}

func assertRetryWorkflowHumanDecision(t *testing.T, source *retryWorkflowSource, engine *retryWorkflowEngine, daemon *humanDecisionDaemon) {
	t.Helper()
	reason, revisions := "", -1
	if len(source.escalations) > 0 {
		reason, revisions = string(source.escalations[0].Reason), source.escalations[0].RevisionCount
	}
	t.Logf("transcript: engine_turns=%d classifier_calls=%d gate_evaluations=%d escalations=%d reason=%q revisions=%d",
		engine.turns, daemon.classifications, len(source.evaluations), len(source.escalations), reason, revisions)
	if len(source.escalations) != 1 {
		t.Fatalf("escalations = %+v after %d engine turns, want one escalation", source.escalations, engine.turns)
	}
	event := source.escalations[0]
	if event.Reason != executor.EscalationReasonHumanReviewRequest || event.Question != "Review the baseline failure? Human review requested at verification. environment – Failure reproduces on the base." || event.RevisionCount != 0 {
		t.Errorf("escalation reason=%q question=%q revisions=%d, want the provider's human decision on the first turn", event.Reason, event.Question, event.RevisionCount)
	}
	if engine.turns != 1 || len(source.evaluations) != 1 || source.evaluations[0].Attempt != 1 {
		t.Errorf("engine turns=%d, gate evaluations=%+v, want one turn and one evaluation on attempt 1", engine.turns, source.evaluations)
	}
	if daemon.classifications == 0 {
		t.Error("workflow never consulted the daemon retry classifier")
	}
}

type retryWorkflowLeaser struct {
	lease *executor.TaskLease
	stop  context.CancelFunc
}

func (l *retryWorkflowLeaser) LeaseTask(context.Context) (*executor.TaskLease, error) {
	if l.lease == nil {
		// With one slot, this poll happens after the leased task has finished.
		l.stop()
		return nil, context.Canceled
	}
	lease := l.lease
	l.lease = nil
	return lease, nil
}

func (*retryWorkflowLeaser) RenewLease(_ context.Context, ref executor.LeaseRef) (worker.LeaseRenewal, error) {
	now := time.Now().UTC()
	return worker.LeaseRenewal{Lease: ref, ServerTime: now, ExpiresAt: now.Add(time.Minute)}, nil
}

func (*retryWorkflowLeaser) Register(context.Context, worker.WorkerIdentity) (worker.RegisterResponse, error) {
	return worker.RegisterResponse{Accepted: true, HeartbeatInterval: 30 * time.Second}, nil
}

func (*retryWorkflowLeaser) Heartbeat(context.Context) (worker.HeartbeatResponse, error) {
	return worker.HeartbeatResponse{OK: true}, nil
}

func (*retryWorkflowLeaser) Close() error { return nil }

type retryWorkflowSource struct {
	executionSource
	escalations []executor.EscalationEvent
	evaluations []executor.GateEvaluationRecord
}

func (s *retryWorkflowSource) Escalate(_ context.Context, _ string, event executor.EscalationEvent) error {
	s.escalations = append(s.escalations, event)
	return nil
}

func (s *retryWorkflowSource) RecordGateEvaluation(_ context.Context, record executor.GateEvaluationRecord) error {
	s.evaluations = append(s.evaluations, record)
	return nil
}

type retryWorkflowEngine struct{ turns int }

func (e *retryWorkflowEngine) Execute(context.Context, executor.TaskLease, *executor.Workspace) (gate.StageOutput, error) {
	e.turns++
	return gate.StageOutput{Data: "fixture output"}, nil
}

type humanDecisionGate struct{}

func (humanDecisionGate) RunGates(context.Context, []string, gate.StageOutput) (*gate.RunResult, error) {
	return &gate.RunResult{
		Results:     []gate.GateResult{{GateName: "verification", Passed: false}},
		Violations:  []gate.Violation{{Type: "environment", Severity: "CRITICAL", Description: "Failure reproduces on the base"}},
		Annotations: []any{map[string]string{"action_class": "HUMAN_DECISION"}},
	}, nil
}

type humanDecisionDaemon struct {
	classifications int
}

func (d *humanDecisionDaemon) Send(_ context.Context, req *plugin.Request) (*plugin.Response, error) {
	var result any = struct{}{}
	switch req.Method {
	case daemonproto.MethodRetryClassify:
		var params daemonproto.RetryClassifyParams
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return nil, err
		}
		if len(params.Violations) != 1 || params.Violations[0].Severity != "CRITICAL" || len(params.Annotations) != 1 ||
			string(params.Annotations[0]) != `{"action_class":"HUMAN_DECISION"}` {
			return nil, fmt.Errorf("unexpected retry classification input: %s", req.Params)
		}
		d.classifications++
		result = daemonproto.RetryClassifyResult{Labels: []string{"HUMAN_DECISION"}, ShouldEscalate: true, EscalateIndices: []int{0}}
	case daemonproto.MethodRetryPrompt:
		result = daemonproto.RetryPromptResult{Question: "Review the baseline failure?"}
	}
	raw, err := json.Marshal(result)
	return &plugin.Response{Type: plugin.TypeResponse, RequestID: req.RequestID, Result: raw}, err
}

func (*humanDecisionDaemon) Listen(context.Context) <-chan plugin.Message { return nil }
func (*humanDecisionDaemon) Close() error                                 { return nil }
