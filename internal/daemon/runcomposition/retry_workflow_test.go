//go:build unix

package runcomposition_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	iexecutor "wefthq.dev/weft/internal/executor"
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
	source, engine := runPoolFixture(t, caps, retryWorkflowLease())
	assertRetryWorkflowHumanDecision(t, source, engine, daemon)
}

func runPoolFixture(t *testing.T, caps runcomposition.Capabilities, lease executor.TaskLease) (*retryWorkflowSource, *retryWorkflowEngine) {
	t.Helper()
	// The in-memory engine starts no native process to observe.
	caps.ProcessObserverFactory = nil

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
	return source, engine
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
	return metricsCapabilities(t, false)
}
func metricsCapabilities(t *testing.T, scoped bool) (runcomposition.Capabilities, *humanDecisionDaemon) {
	daemon := &humanDecisionDaemon{scoped: scoped, root: t.TempDir()}
	comp := &plugin.Component{Enabled: true}
	if scoped {
		comp.Capabilities = []plugin.CapabilityDecl{{Name: "daemon:omega-by-model-gate-v1", Category: "worker", Trust: "local"}}
	}
	manager := plugin.NewPluginManager()
	manager.InsertTestPlugin("fixture", &plugin.ManagedPlugin{
		Discovered: plugin.DiscoveredPlugin{Manifest: &plugin.Manifest{Name: "fixture", Components: plugin.NewComponentMap(map[string]*plugin.Component{"daemon": comp})}, Source: plugin.SourceProject},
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
	if len(daemon.metrics) != 0 {
		t.Fatal("human decision queried omega")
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

type retryWorkflowEngine struct {
	turns  int
	effort string
}

func (e *retryWorkflowEngine) Execute(_ context.Context, lease executor.TaskLease, _ *executor.Workspace) (gate.StageOutput, error) {
	if lease.StageExecution != nil {
		e.effort = lease.StageExecution.Options["effort"]
	}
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
	root            string
	revision        uint64
	classifications int
	metrics         []json.RawMessage
	score           float64
	stable          bool
	scoped          bool
}

func (d *humanDecisionDaemon) Send(_ context.Context, req *plugin.Request) (*plugin.Response, error) {
	var result any = struct{}{}
	switch req.Method {
	case public.MethodRunContract:
		result = public.RunContractResult{Version: 1, PoolAdmission: true, RunBinding: true, ExecutionSettingsVersion: 1, RunStateVersion: 1}
	case public.MethodWorkerRunState:
		p, err := public.DecodeWorkerRunStateParams(req.Params)
		if err != nil {
			return nil, err
		}
		response := public.WorkerRunStateResult{WorkerExecutionBinding: p.WorkerExecutionBinding, Version: 1, Operation: p.Operation}
		switch p.Operation {
		case "context":
			dir, err := executor.RetainedSessionDirectory(d.root, p.Run.RunID)
			if err != nil {
				return nil, err
			}
			c := public.PoolStateContext(executor.RunStateContext{ScopeID: d.root, Subject: executor.RunStateSubject{Owner: "owner", Store: "store", TaskRef: "fixture"}, AuthorRef: "author", Workflow: executor.RunStateWorkflow{Name: "fixture", SHA256: strings.Repeat("a", 64)}, ExecutionID: p.ExecutionID, Run: *p.Run, SessionDirectory: dir})
			response.Context = &c
		case "load":
			response.State = &executor.RunState{RunID: p.Run.RunID, Revision: d.revision}
		case "apply":
			d.revision++
			response.Receipt = &executor.RunStateReceipt{RunID: p.Run.RunID, Revision: d.revision, Digest: p.Digest}
		}
		result = response
	case "task_get":
		result = map[string]any{"found": true, "task": map[string]string{"id": "fixture", "container_id": "project"}}
	case "metrics":
		d.metrics = append(d.metrics, req.Params)
		var params map[string]string
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return nil, err
		}
		entry := map[string]any{"omega": d.score, "stable": d.stable, "sample_size": 5, "pairs": 10}
		if d.scoped {
			for _, k := range []string{"project_id", "model", "gate_name", "effort"} {
				if v := params[k]; v != "" {
					entry[k] = v
				}
			}
		} else {
			entry["sample_size"], entry["model"], entry["gates"] = 80, "sonnet", []any{}
			entry["pairs"] = []any{map[string]any{"gate1": "a", "gate2": "b", "omega": d.score, "intersection_size": 1, "union_size": 2}}
		}
		result = map[string]any{"fixture": entry, "native": entry}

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

func TestWorkerLoop_PoolConsultsOmega(t *testing.T) {
	for _, tc := range []struct {
		name, model string
	}{
		{"ResolvedModel", "M"}, {"UnknownModelUsesEngineOnly", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			caps, d := metricsCapabilities(t, true)
			d.score, d.stable = .75, true
			caps.Gates = &nativeCompositionGates{rejectFirst: true}
			lease := retryWorkflowLease()
			lease.Contract.Model = tc.model
			source, engine := runPoolFixture(t, caps, lease)
			if len(d.metrics) != 1 || engine.turns != 1 || len(source.escalations) != 1 || source.escalations[0].Reason != "WEAK_ENGINE" || len(source.evaluations) != 1 {
				t.Fatalf("metrics=%s turns=%d events=%v", d.metrics, engine.turns, source.escalations)
			}
			want := map[string]string{"engine": "fixture", "project_id": "project"}
			if tc.model != "" {
				want["model"] = tc.model
				want["gate_name"] = "verification"
			}
			var got map[string]string
			if err := json.Unmarshal(d.metrics[0], &got); err != nil || !maps.Equal(got, want) || source.evaluations[0].Model != tc.model {
				t.Fatalf("query=%s want=%v audit=%v", d.metrics[0], want, source.evaluations)
			}
		})
	}
}

func TestPoolLegacyOmegaDoesNotEscalate(t *testing.T) {
	caps, d := metricsCapabilities(t, false)
	d.score, d.stable = .75, true
	caps.Gates = &nativeCompositionGates{rejectFirst: true}
	lease := retryWorkflowLease()
	lease.Contract.Model = "M"
	source, engine := runPoolFixture(t, caps, lease)
	if len(source.escalations) != 0 || engine.turns != 2 || len(source.evaluations) != 2 {
		t.Fatalf("legacy omega escalated or skipped retry: metrics=%s turns=%d evaluations=%v escalations=%v",
			d.metrics, engine.turns, source.evaluations, source.escalations)
	}
	if len(d.metrics) != 0 {
		t.Fatalf("unscoped provider queried metrics %s, want no query", d.metrics)
	}
}

func TestAdhocDispatch_TasklessScopedOmegaReturnsNoSignal(t *testing.T) {
	f := nativeComposition(t, executionTwoStates+"gate_bindings:\n - {transition: {from: alpha, to: beta}, gate: inspect, auto: true}\ngates: {inspect: {}}\n")
	f.gates.rejectFirst = true
	caps, d := metricsCapabilities(t, true)
	capture := &limitsCapture{}
	f.deps.Registry.RegisterAdapter("codex", func(cfg iexecutor.ExecutorConfig) (iexecutor.Executor, error) {
		return limitsSessionAdapter{capture: capture, cfg: cfg}, nil
	})
	caps.Gates = f.gates
	caps.Prompts = worker.DefaultPromptContextExtractor()
	d.score, d.stable = .75, true
	f.deps.Adhoc.Capabilities = caps
	out, err := f.run(t)
	if len(d.metrics) != 0 {
		t.Fatalf("taskless scoped query read metrics %s, want no signal", d.metrics)
	}
	if err != nil || len(capture.snapshot()) != 3 || f.gates.calls != 2 || out.Observation.Terminal.Kind != executor.TerminalReportComplete {
		t.Fatalf("taskless scoped omega did not follow retry policy: calls=%d err=%v outcome=%+v", f.gates.calls, err, out.Observation)
	}
}

func TestAdhocDispatch_LegacyOmegaDoesNotEscalate(t *testing.T) {
	f := nativeComposition(t, executionTwoStates+"gate_bindings:\n - {transition: {from: alpha, to: beta}, gate: inspect, auto: true}\ngates: {inspect: {}}\n")
	f.gates.rejectFirst = true
	caps, d := metricsCapabilities(t, false)
	capture := &limitsCapture{}
	f.deps.Registry.RegisterAdapter("codex", func(cfg iexecutor.ExecutorConfig) (iexecutor.Executor, error) {
		return limitsSessionAdapter{capture: capture, cfg: cfg}, nil
	})
	caps.Gates = f.gates
	caps.Prompts = worker.DefaultPromptContextExtractor()
	d.score, d.stable = .75, true
	f.deps.Adhoc.Capabilities = caps
	out, err := f.run(t)
	if len(d.metrics) != 0 {
		t.Fatalf("unscoped provider queried metrics %s, want no query", d.metrics)
	}
	if err != nil || len(capture.snapshot()) != 3 || f.gates.calls != 2 || out.Observation.Terminal.Kind != executor.TerminalReportComplete {
		t.Fatalf("legacy omega did not follow retry policy: calls=%d err=%v outcome=%+v", f.gates.calls, err, out.Observation)
	}
}

func TestWorkerLoop_PoolGateRecordsEffectiveEffort(t *testing.T) {
	for _, want := range []string{"high", "medium"} {
		t.Run(want, func(t *testing.T) {
			caps, d := metricsCapabilities(t, true)
			d.revision = 1
			d.score, d.stable = 1, true
			caps.Gates = &nativeCompositionGates{rejectFirst: true}
			lease := retryWorkflowLease()
			lease.Contract.ExecutionSettingsVersion = executor.ExecutionSettingsVersion
			lease.Contract.ExecutorDefaults = executor.ExecutionSettingsSnapshot{"fixture": {Adapter: "fixture", Model: "model", Options: map[string]string{"effort": "low"}}}
			lease.Contract.ExecutorOptions = map[string]string{"effort": "medium"}
			if want == "high" {
				lease.Workflow.ProcessYAML = strings.Replace(lease.Workflow.ProcessYAML, "executor_action: execute", "executor_action: execute, execution: {options: {effort: high}}", 1)
			}
			source, engine := runPoolFixture(t, caps, lease)
			var params daemonproto.MetricsParams
			if engine.effort != want || len(source.evaluations) != 1 || source.evaluations[0].Effort != want || len(d.metrics) != 1 || json.Unmarshal(d.metrics[0], &params) != nil || params.Effort != want || len(source.escalations) != 1 || source.escalations[0].Reason != "WEAK_ENGINE" {
				t.Fatalf("engine=%+v audits=%+v metrics=%s events=%+v", engine, source.evaluations, d.metrics, source.escalations)
			}
		})
	}
}

func TestAdhocDispatch_GateRecordsEffectiveEffort(t *testing.T) {
	f := nativeComposition(t, executionTwoStates+`gate_bindings:
 - {transition: {from: alpha, to: beta}, gate: first, auto: true}
 - {transition: {from: beta, to: omega}, gate: second, auto: true}
gates: {first: {}, second: {}}
`)
	var efforts []string
	capture := &limitsCapture{}
	f.deps.Registry.RegisterAdapter("codex", func(cfg iexecutor.ExecutorConfig) (iexecutor.Executor, error) {
		efforts = append(efforts, cfg.Options["effort"])
		return limitsSessionAdapter{capture: capture, cfg: cfg}, nil
	})
	out, err := f.run(t)
	if err != nil {
		t.Fatal(err)
	}
	var records []executor.GateEvaluationRecord
	for _, r := range out.Observation.Events {
		if r.Accepted && r.Event != nil && r.Event.Kind == "gate_evaluation" {
			var record executor.GateEvaluationRecord
			if err := json.Unmarshal(r.Event.Payload, &record); err != nil {
				t.Fatal(err)
			}
			records = append(records, record)
		}
	}
	if len(records) != 2 {
		t.Fatalf("audits %+v", records)
	}
	for i, want := range []string{"high", "medium"} {
		if records[i].Effort != want || records[i].GateName != []string{"first", "second"}[i] || len(efforts) != 2 || efforts[i] != want {
			t.Fatalf("stage %d audit %+v options=%v", i, records[i], efforts)
		}
	}
}
