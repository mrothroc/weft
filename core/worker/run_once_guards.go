package worker

import (
	"context"
	"errors"
	"time"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

type runExecutionDeps struct {
	finalizer          *executor.RunFinalizer
	runStates          executor.RunStateStore
	source             executor.TaskSource
	provisioner        executor.Provisioner
	factory            EngineFactory
	gates              executor.GateRunnerIface
	checkpoints        executor.CheckpointStore
	gateRetryMax       int
	gateRetryBaseDelay time.Duration
	metrics            executor.MetricsCollector
	session            *executor.RunEventSession
	steps              executor.StepTimingRecorder
	workspace          *leaseWorkspaceProvisioner
	workflow           *WorkflowRunner
	// stageProvenance is this run's log, handed back by runWithFinalizer.
	// It is held here rather than on the shared runner so the observation
	// never reads another run's state.
	stageProvenance *stageProvenanceLog
	locker          TaskLocker
}

func (d *runExecutionDeps) closeWorkspace() {
	if d.workspace != nil {
		d.workspace.closeObservation()
	}
}
func (r *RunOnceExecutor) guardRunEffects(ctx context.Context, h *LeaseHandle, lease *executor.TaskLease, next uint64, expectation string) (*runExecutionDeps, error) {
	factory, err := parkedFactory(r.config.Provisioner, lease)
	if err != nil {
		return nil, err
	}
	provider, workspace := scopeRunWorkspace(factory, h)
	d, err := bindRunReporting(r.config, h, provider, next, expectation)
	if err != nil {
		return nil, err
	}
	d.workspace = workspace
	d.factory = guardRunEngineFactory(r.config.EngineFactory, h, d.session)
	d.gates = newGuardedRunGates(r.config.Gates, h, d.session)
	if r.config.Locker != nil {
		d.locker = guardedTaskLocker{r.config.Locker, h}
	}
	// A configured runner also supplies flat gate metadata; it does not select
	// workflow execution. A managed flat run with no builder remains refused.
	if lease.Workflow != nil || r.config.Workflow != nil {
		workflow := NewWorkflowRunner(d.source, d.factory, d.provisioner, d.gates)
		if r.config.Workflow != nil {
			copy := *r.config.Workflow
			workflow = &copy
			workflow.reporter = d.source
			workflow.engineFactory = d.factory
			workflow.provisioner = d.provisioner
			workflow.gateRunner = d.gates
		}
		if r.config.PromptContextExtractor != nil {
			workflow.promptCtxExtractor = r.config.PromptContextExtractor
		}
		_, configuredManaged := r.config.Provisioner.(executor.LeaseWorkspaceProvisioner)
		// Preserve managed mode captured before a provider hides its scoping port.
		workflow.managedWorkspace = workflow.managedWorkspace || configuredManaged
		workflow.executionSettingsVersion = r.config.ExecutionSettingsVersion
		workflow.placementProfile = r.config.PlacementExecutionProfile
		workflow.checkpointStore = d.checkpoints
		workflow.runStates = d.runStates
		workflow.artifactHooks = guardArtifactHooks(r.config.Artifacts, h, d.session)
		workflow.stageIdentityResolver = r.config.StageIdentityResolver
		if workflow.workspaceDehydrator != nil {
			workflow.workspaceDehydrator = guardedWorkspaceDehydrator{workflow.workspaceDehydrator, h}
		}
		if workflow.dehydrator != nil {
			workflow.dehydrator = guardedDehydrator{workflow.dehydrator, h}
		}
		d.workflow = workflow
	}
	return d, nil
}
func guardRunEngineFactory(factory EngineFactory, h *LeaseHandle, s *executor.RunEventSession) EngineFactory {
	return func(name string) (executor.RuntimeEngine, error) {
		if err := s.CheckWorkflowEffects(); err != nil {
			return nil, err
		}
		if err := h.Check(); err != nil {
			return nil, err
		}
		if factory == nil {
			return nil, errors.New("engine factory unavailable")
		}
		engine, err := factory(name)
		h.observeRefusal(err)
		if loss := h.LossError(); loss != nil {
			return nil, loss
		}
		if err != nil {
			return nil, err
		}
		base := &guardedRunEngine{guardEngine(engine, h), s}
		if tail, ok := engine.(executor.OutputTailer); ok {
			return &guardedRunTailEngine{base, tail}, nil
		}
		return base, nil
	}
}

type guardedRunEngine struct {
	engine  executor.RuntimeEngine
	session *executor.RunEventSession
}

func (e *guardedRunEngine) Execute(ctx context.Context, lease executor.TaskLease, ws *executor.Workspace) (gate.StageOutput, error) {
	if err := e.session.CheckWorkflowEffects(); err != nil {
		return gate.StageOutput{}, err
	}
	return e.engine.Execute(ctx, lease, ws)
}

type guardedRunTailEngine struct {
	*guardedRunEngine
	executor.OutputTailer
}
type guardedRunGates struct {
	runner  executor.GateRunnerIface
	handle  *LeaseHandle
	session *executor.RunEventSession
}

func (g guardedRunGates) RunGates(ctx context.Context, names []string, output gate.StageOutput) (*gate.RunResult, error) {
	if executor.RunDeadlineExceeded(ctx) {
		return nil, context.DeadlineExceeded
	}
	if err := g.session.CheckWorkflowEffects(); err != nil {
		return nil, err
	}
	if len(names) == 0 {
		if err := g.handle.Check(); err != nil {
			return nil, err
		}
		return &gate.RunResult{Accepted: true}, nil
	}
	if g.runner == nil {
		return nil, errors.New("gate execution capability unavailable")
	}
	return (guardedGates{g.runner, g.handle}).RunGates(ctx, names, output)
}

type guardedRunEventSink struct {
	sink   executor.EventSink
	handle *LeaseHandle
}

func guardEventSink(s executor.EventSink, h *LeaseHandle) executor.EventSink {
	return &guardedRunEventSink{s, h}
}
func (s *guardedRunEventSink) Deliver(ctx context.Context, e executor.RunEvent) (executor.EventReceipt, error) {
	if err := s.handle.LossError(); err != nil {
		return executor.EventReceipt{}, err
	}
	if e.Durability == "best-effort" && e.Kind != "recovery_hold" && !s.handle.Active() {
		return executor.EventReceipt{}, errLeaseSettling
	}
	var requiredKind string
	if e.Durability == "required" {
		requiredKind = e.Kind
	}
	bound, done := s.handle.boundEventCall(ctx, requiredKind)
	defer done()
	receipt, err := s.sink.Deliver(bound, e)
	if e.Durability == "required" {
		s.handle.observeRefusal(err)
	}
	return receipt, err
}

type guardedRunMetricsCollector struct {
	collector executor.MetricsCollector
	handle    *LeaseHandle
}

func guardRunMetrics(c executor.MetricsCollector, h *LeaseHandle) executor.MetricsCollector {
	if c == nil {
		return nil
	}
	return &guardedRunMetricsCollector{c, h}
}
func (m *guardedRunMetricsCollector) RecordGateResult(ctx context.Context, task, name string, value executor.GateMetrics) error {
	if err := m.handle.Check(); err != nil {
		return err
	}
	bound, done := m.handle.boundCall(ctx)
	defer done()
	err := m.collector.RecordGateResult(bound, task, name, value)
	if loss := m.handle.LossError(); loss != nil {
		return loss
	}
	return err
}
func (m *guardedRunMetricsCollector) Aggregate(ctx context.Context) (*executor.AggregatedMetrics, error) {
	bound, done := m.handle.boundCall(ctx)
	defer done()
	return m.collector.Aggregate(bound)
}

// Preserve optional observation, including its absence, through effect guards.
func newGuardedRunGates(r executor.GateRunnerIface, h *LeaseHandle, s *executor.RunEventSession) executor.GateRunnerIface {
	base := guardedRunGates{r, h, s}
	if observer, ok := r.(GatePromptCapabilityObserver); ok {
		return guardedPromptGates{base, observer}
	}
	return base
}

type guardedPromptGates struct {
	guardedRunGates
	observer GatePromptCapabilityObserver
}

func (g guardedPromptGates) ObserveGatePromptCapabilities(ctx context.Context, names []string) (map[string][]string, func(context.Context) error, error) {
	check := func(ctx context.Context) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := g.session.CheckWorkflowEffects(); err != nil {
			return err
		}
		return g.handle.Check()
	}
	if err := check(ctx); err != nil {
		return nil, nil, err
	}
	caps, validate, err := g.observer.ObserveGatePromptCapabilities(ctx, names)
	if err != nil {
		return nil, nil, err
	}
	if validate == nil {
		return caps, nil, nil
	}
	return caps, func(ctx context.Context) error {
		if err := check(ctx); err != nil {
			return err
		}
		return validate(ctx)
	}, nil
}
