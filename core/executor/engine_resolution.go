package executor

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"wefthq.dev/weft/core/process"
)

const StageEngineUnavailable = "STAGE_ENGINE_UNAVAILABLE"
const ExecutorRequired = "EXECUTOR_REQUIRED"
const StageModelRequired = "STAGE_MODEL_REQUIRED"

// EngineUnavailableError refuses an explicitly selected but unusable engine.
type EngineUnavailableError struct {
	Engine, Adapter, Source string
	Cause                   error
}

func (e *EngineUnavailableError) ReasonCode() string { return StageEngineUnavailable }
func (e *EngineUnavailableError) Unwrap() error      { return e.Cause }
func (e *EngineUnavailableError) Error() string {
	message := fmt.Sprintf("%s: engine %q", e.ReasonCode(), e.Engine)
	if e.Adapter != "" {
		message += fmt.Sprintf(" adapter %q", e.Adapter)
	}
	if e.Source != "" {
		message += "; " + e.Source + " replaces the entire built-in recipe; no fallback; repair or remove the definition and restart execution"
	}
	if e.Cause != nil {
		message += ": " + e.Cause.Error()
	}
	return message
}

// ExecutorRequiredError means no engine was selected, rather than a bad name.
// Queue names the queue that required the engine; empty keeps the historical
// local-queue wording so existing surfaces render unchanged.
type ExecutorRequiredError struct {
	Available []string
	Queue     string
}

func (e *ExecutorRequiredError) ReasonCode() string { return ExecutorRequired }
func (e *ExecutorRequiredError) Error() string {
	queue := e.Queue
	if queue == "" {
		queue = "local"
	}
	names := slices.Clone(e.Available)
	slices.Sort(names)
	available := strings.Join(names, ", ")
	if available == "" {
		available = "none (no " + queue + " executors are registered)"
	}
	return ExecutorRequired + ": " + queue + " enqueue requires an executor: required engine is empty; available executors: " + available
}

// StageModelRequiredError refuses a staged run whose stage would open a native
// session without a resolved model. ADR 0022 section 4 requires re-passing that
// model on every turn, including resume.
type StageModelRequiredError struct{ State, Engine, Adapter string }

func (e *StageModelRequiredError) ReasonCode() string { return StageModelRequired }
func (e *StageModelRequiredError) Error() string {
	return fmt.Sprintf("%s: stage %q runs engine %q (adapter %s) in a native session, which requires a resolved model for session affinity; pass --model, set model for executor %q in daemon.yaml, or declare execution.model on the stage", StageModelRequired, e.State, e.Engine, e.Adapter, e.Engine)
}

// NativeSessionAdapter reports adapters whose staged invocations run in a
// native engine session.
func NativeSessionAdapter(adapter string) bool { return adapter == "codex" || adapter == "pi" }

// NativeSessionAdapterWithProfile reports whether the trusted placement opens
// native sessions for this adapter.
func NativeSessionAdapterWithProfile(profile PlacementExecutionProfile, adapter string) bool {
	return profile.capabilities.SessionAffinity && NativeSessionAdapter(adapter)
}

// CheckStageModels refuses, before any effect, a staged run that can reach an
// engine stage which would open a native session with no resolved model. It
// follows every declared edge from start (revision back-edges included) and
// stops at end, an arrival boundary unless it is also the entry. It resolves
// each stage exactly as the runner does; selection failures are left to the
// checks that own them.
func CheckStageModels(def *process.ProcessDefinition, start, end string, base TaskLease) error {
	profile, _ := BuiltinPlacementExecutionProfile("pool")
	return CheckStageModelsWithProfile(profile, def, start, end, base)
}

// CheckStageModelsWithProfile applies the native-session model requirement
// only to placements that open native sessions.
func CheckStageModelsWithProfile(profile PlacementExecutionProfile, def *process.ProcessDefinition, start, end string, base TaskLease) error {
	if def == nil || !profile.capabilities.SessionAffinity {
		return nil
	}
	if start == "" {
		start = def.Initial
	}
	seen := map[string]bool{start: true}
	for queue := []string{start}; len(queue) > 0; queue = queue[1:] {
		name := queue[0]
		if name == end && name != start {
			continue // end is an arrival boundary: its engine never runs
		}
		state := def.States[name]
		if state.ExecutorAction != "" && !state.Terminal {
			stage, err := ResolveExecution(base, state.Execution)
			if err == nil && NativeSessionAdapterWithProfile(profile, stage.Adapter) && stage.Model == "" {
				return &StageModelRequiredError{State: name, Engine: stage.Engine, Adapter: stage.Adapter}
			}
		}
		if name == end {
			continue // a single-stage run stops at its entry
		}
		next := append(slices.Clone(def.Transitions[name]), def.Universal...)
		slices.Sort(next)
		for _, to := range next {
			if !seen[to] {
				seen[to] = true
				queue = append(queue, to)
			}
		}
	}
	return nil
}

// IsEngineSelectionError identifies causes that must survive handled reporting.
func IsEngineSelectionError(err error) bool {
	var unavailable *EngineUnavailableError
	var required *ExecutorRequiredError
	return errors.As(err, &unavailable) || errors.As(err, &required)
}

// ResolveExecution resolves an invocation from a frozen catalogue. It does not
// choose a default for an empty engine, probe binaries, or establish a session.
func ResolveExecution(base TaskLease, settings *process.ExecutionSettings) (*StageExecution, error) {
	selected := base.RequiredEngine
	if settings != nil && settings.Engine != "" {
		selected = settings.Engine
	}
	if selected == "" {
		return nil, &ExecutorRequiredError{Available: slices.Sorted(maps.Keys(base.Contract.ExecutorDefaults))}
	}
	defaults, ok := base.Contract.ExecutorDefaults[selected]
	if !ok {
		return nil, &EngineUnavailableError{Engine: selected}
	}
	stage := &StageExecution{Engine: selected, Adapter: defaults.Adapter, Model: defaults.Model, Options: maps.Clone(defaults.Options), Sandbox: defaults.Sandbox, WorkDir: defaults.WorkDir}
	if stage.Options == nil {
		stage.Options = map[string]string{}
	}
	if selected == base.RequiredEngine {
		if base.Contract.Model != "" {
			stage.Model = base.Contract.Model
		}
		maps.Copy(stage.Options, base.Contract.ExecutorOptions)
	}
	if settings != nil {
		if settings.ModelSet || settings.Model != "" {
			stage.Model = settings.Model
		}
		maps.Copy(stage.Options, settings.Options)
	}
	var timeout *time.Duration
	if settings != nil {
		timeout = settings.ExecutionTimeout
	}
	stage.ExecutionTimeout, _ = ResolveExecutionTimeout(base.Contract.RunExecutionTimeout, timeout, defaults.ExecutionTimeout, base.Contract.ExecutionTimeout)
	return stage, nil
}
