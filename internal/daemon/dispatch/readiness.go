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

// probeEngineReadiness runs an optional, bounded, pre-effect readiness probe for
// the selected engine. It never executes the engine and never contacts a model:
// an adapter without a probe, or one reporting Unknown or an error, proceeds.
// Only a proven unavailable credential refuses, before any admission effect.
func (s *Service) probeEngineReadiness(ctx context.Context, engine string) error {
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
	probeCtx, cancel := context.WithTimeout(ctx, s.readinessProbeTimeout())
	defer cancel()
	state, err := probe.ProbeReadiness(probeCtx)
	if err != nil {
		slog.WarnContext(ctx, "engine readiness probe failed; proceeding", "engine", engine, "error", err)
		return nil
	}
	if state == iexecutor.ReadinessUnavailable {
		return &iexecutor.EngineAuthUnavailableError{Engine: engine}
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
	engines, err := p.readinessEngines(contract)
	if err != nil {
		return err
	}
	for _, engine := range engines {
		if err := s.probeEngineReadiness(ctx, engine); err != nil {
			return err
		}
	}
	return nil
}

func (p *PreparedDispatch) readinessEngines(contract executor.TaskContract) ([]string, error) {
	if p.workflow == nil {
		return []string{p.input.Executor}, nil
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

	var engines []string
	seen := make(map[string]bool)
	for _, stage := range stages {
		engine := p.input.Executor
		if stage.Execution != nil && stage.Execution.Engine != "" {
			engine = stage.Execution.Engine
		}
		if !seen[engine] {
			seen[engine] = true
			engines = append(engines, engine)
		}
	}
	return engines, nil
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
