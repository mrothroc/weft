package dispatch

import (
	"cmp"
	"context"
	"log/slog"
	"slices"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/process"
	"wefthq.dev/weft/core/worker"
	iexecutor "wefthq.dev/weft/internal/executor"
)

// readinessProbeTimeout resolves the bounded engine-auth preflight budget.
func (s *Service) readinessProbeTimeout() time.Duration {
	if s.deps.ReadinessProbeTimeout > 0 {
		return s.deps.ReadinessProbeTimeout
	}
	return iexecutor.DefaultReadinessProbeTimeout
}

type readinessKey struct{ engine, model string }

// probeEngineReadiness runs an optional, bounded, pre-effect readiness probe for
// the selected engine. It never executes the engine and never contacts a model:
// an adapter without a probe, or one reporting Unknown or an error, proceeds.
// Only a proven unavailable credential refuses, before any admission effect.
func (s *Service) probeEngineReadiness(ctx context.Context, name string, stage *executor.StageExecution, seen map[readinessKey]bool) error {
	engine := stage.Engine
	if s.deps.Registry == nil || engine == "" {
		return nil
	}
	instance, err := s.deps.Registry.Get(engine)
	if err != nil {
		slog.WarnContext(ctx, "engine readiness probe lookup failed; proceeding", "engine", engine, "error", err)
		return nil
	}
	probe, ok := instance.(iexecutor.ReadinessProbe)
	if !ok {
		return nil
	}
	key := readinessKey{engine: engine}
	check := probe.ProbeReadiness
	if byModel, ok := probe.(iexecutor.ModelReadinessProbe); ok {
		key.model = stage.Model
		check = func(ctx context.Context) (iexecutor.Readiness, error) {
			return byModel.ProbeReadinessForModel(ctx, stage.Model)
		}
	}
	if seen[key] {
		return nil
	}
	seen[key] = true
	probeCtx, cancel := context.WithTimeout(ctx, s.readinessProbeTimeout())
	defer cancel()
	state, err := check(probeCtx)
	if err != nil {
		slog.WarnContext(ctx, "engine readiness probe failed; proceeding", "engine", engine, "error", err)
		return nil
	}
	if state == iexecutor.ReadinessUnavailable {
		return &iexecutor.EngineAuthUnavailableError{Engine: engine, Stage: name, Adapter: stage.Adapter}
	}
	return nil
}

// Planning must include the same possible rewinds as the eventual lease.
const adhocRevisionBudget = 10

func (p *PreparedDispatch) probeAdhocReadiness(ctx context.Context, contract executor.TaskContract) error {
	s := p.service
	if s.deps.Registry == nil {
		return nil
	}
	stages, err := p.readinessStages(contract)
	if err != nil {
		return err
	}
	// Mirror the lease's run-level model and use the same precedence as the
	// runner. Legacy flat requests have no frozen execution catalogue.
	contract.Model = p.input.Model
	if len(contract.ExecutorDefaults) == 0 {
		contract.ExecutorDefaults = p.config.ExecutorDefaults
		if len(contract.ExecutorDefaults) == 0 {
			contract.ExecutorDefaults = s.deps.Registry.ExecutionDefaults()
		}
	}
	base := executor.TaskLease{RequiredEngine: p.input.Executor, Contract: contract}
	seen := make(map[readinessKey]bool)
	for _, target := range stages {
		stage, err := executor.ResolveExecution(base, target.Execution)
		if err != nil {
			// Selection errors belong to the engine resolver.
			continue
		}
		if err := s.probeEngineReadiness(ctx, target.Name, stage, seen); err != nil {
			return err
		}
	}
	return nil
}

func (p *PreparedDispatch) readinessStages(contract executor.TaskContract) ([]worker.ExecutableStage, error) {
	if p.workflow == nil {
		return []worker.ExecutableStage{{}}, nil
	}

	def, err := p.workflow.EffectiveDefinition()
	if err != nil {
		return nil, err
	}
	profile, _ := executor.BuiltinPlacementExecutionProfile("adhoc")
	contract.RevisionBudget = adhocRevisionBudget
	stages, err := worker.ExecutableStages(*p.workflow, def, profile, contract, p.rangePlan)
	if err != nil {
		// After bounds validation the only enumeration failure is an opaque
		// artifact route. Such workflows are valid for ad hoc execution.
		entry, target, boundsErr := worker.ResolveWorkflowExecutionBounds(*p.workflow, def, profile, contract, p.rangePlan)
		if boundsErr != nil {
			return nil, boundsErr
		}
		stages = artifactReadinessStages(def, entry, target, p.rangePlan)
	}

	return stages, nil
}

// An artifact receipt can choose a successor at runtime. Cover possible
// work through declared edges, confined to the admitted corridor for ranges.
func artifactReadinessStages(def *process.ProcessDefinition, entry, target string, plan *worker.WorkflowRangePlan) []worker.ExecutableStage {
	work := def.WorkStates()
	seen := make(map[string]bool)
	var stages []worker.ExecutableStage
	queue := []string{entry}
	if plan != nil {
		queue = plan.States
	}
	for len(queue) > 0 {
		name := queue[0]
		queue = queue[1:]
		state := def.States[name]
		if seen[name] || name == target || state.Terminal || (name != entry && state.EscalationHandler != "") {
			continue
		}
		seen[name] = true
		if work[name] {
			stages = append(stages, worker.ExecutableStage{Name: name, Execution: state.Execution})
		}
		if plan == nil {
			queue = append(queue, def.Transitions[name]...)
			queue = append(queue, def.Universal...)
		}
	}
	slices.SortFunc(stages, func(a, b worker.ExecutableStage) int { return cmp.Compare(a.Name, b.Name) })
	return stages
}
