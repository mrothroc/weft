package runtimeinit

import (
	"context"
	"fmt"

	"wefthq.dev/weft/internal/pluginruntime"
	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/plugins/weft-local/internal/designapproval"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	domainstorage "wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/taskpolicy"
	"wefthq.dev/weft/plugins/weft-local/storage"
)

// preconditionStores is the plugin-owned bundle of host stores that weft-local
// preconditions close over. It is constructed inside initRuntimePreconditions
// from the opaque pluginruntime.PreconditionConfig.Provider — keeping the
// SDLC-specific store interface set entirely inside the plugin.
type preconditionStores struct {
	approvalPorts designapproval.Ports
	statusLog     storage.StatusLogStore
	reviewResult  storage.ReviewResultStore
	release       storage.ReleaseStore
}

// preconditionStoresFromProvider extracts the host stores from the opaque
// Provider handle. Each interface is asserted independently so partial
// providers (e.g. fakes that only implement two of three) still register
// closures that degrade gracefully — preserving the earlier behavior
// where each precondition returned a descriptive error when its needed
// store was nil.
func preconditionStoresFromProvider(provider any) preconditionStores {
	bundle := preconditionStores{}
	if provider == nil {
		return bundle
	}
	if s, ok := provider.(storage.StatusLogStore); ok {
		bundle.statusLog = s
	}
	if s, ok := provider.(storage.ReviewResultStore); ok {
		bundle.reviewResult = s
	}
	if s, ok := provider.(storage.ReleaseStore); ok {
		bundle.release = s
	}
	bundle.approvalPorts.Designs, _ = provider.(storage.DesignStore)
	bundle.approvalPorts.Attestations, _ = provider.(domainstorage.DesignAttestationReader)
	bundle.approvalPorts.Grandfathers, _ = provider.(domainstorage.DesignApprovalGrandfatherReader)
	bundle.approvalPorts.Overrides, _ = provider.(domainstorage.DesignOperatorOverrideReader)
	bundle.approvalPorts.Reviews = bundle.reviewResult
	return bundle
}

func initRuntimePreconditions(registry *process.PreconditionRegistry, cfg pluginruntime.PreconditionConfig) error {
	if registry == nil {
		return fmt.Errorf("precondition registry is required")
	}
	stores := preconditionStoresFromProvider(cfg.Provider)
	if err := registry.Register(process.CommonNamespace, designapproval.RequiredCheckName, approvedDesignIfRequired(stores)); err != nil {
		return err
	}
	if err := registry.Register(process.CommonNamespace, "release_in_progress", releaseInProgress(stores)); err != nil {
		return err
	}
	return nil
}

// NewPreconditionRegistry builds a process.PreconditionRegistry populated with
// the weft-local SDLC preconditions (approved_design_if_required and
// release_in_progress), closed over the given store provider. It is the single
// canonical definition of the SDLC precondition set: both the in-process
// runtime-init path (initRuntimePreconditions) and the out-of-process daemon
// stdio handler (scheduler_evaluate_transition in pluginserver) consume it, so
// the fail-closed precondition logic has exactly one source.
//
// provider is the opaque store handle (typically the plugin's storage.Store); the
// preconditions assert it to the concrete storage interfaces they need
// (StatusLogStore, ReviewResultStore, ReleaseStore) and degrade fail-closed
// when a required store is absent — see approvedDesignIfRequired / releaseInProgress.
func NewPreconditionRegistry(provider any) (*process.PreconditionRegistry, error) {
	registry := process.NewPreconditionRegistry()
	if err := initRuntimePreconditions(registry, pluginruntime.PreconditionConfig{Provider: provider}); err != nil {
		return nil, err
	}
	return registry, nil
}

func approvedDesignIfRequired(stores preconditionStores) process.PreconditionFunc {
	return func(ctx context.Context, subject process.TransitionSubject) error {
		_, err := designapproval.EvaluateRequired(ctx, stores.statusLog, stores.approvalPorts, subject.ID)
		return err
	}
}

func releaseInProgress(stores preconditionStores) process.PreconditionFunc {
	return func(ctx context.Context, subject process.TransitionSubject) error {
		task, _ := subject.Raw.(*model.Task)
		return taskpolicy.RequireReleaseAdmission(ctx, task, stores.release)
	}
}

// NewTaskPreconditionEvaluator builds the evaluator that closes the direct-update
// gap: TaskService.Transition now runs the process definition's declared
// `preconditions:` bindings for the edge, not just the dispatch edge. It
// resolves the definition governing the task, selects the checks bound to this
// from/to edge, looks each up in the canonical SDLC precondition registry
// (NewPreconditionRegistry -- the same single source the daemon
// dispatch backend consumes), and returns the FIRST failure, mirroring
// pluginserver/bridge_daemon_dispatch.go handleEvaluateTransition.
//
// Failure posture. Unlike a NIL evaluator (which means the caller never opted
// in and so evaluates nothing), this evaluator has been explicitly opted into
// by buildServices, so it must not silently allow a transition it cannot
// verify:
//   - a definition that cannot be resolved returns the resolution error. This
//     mirrors checkTransition, which treats process resolution as
//     authoritative when configured rather than falling back to the static
//     lifecycle after a resolver error (that fallback can admit an edge the
//     project's process intentionally excludes), and mirrors
//     SDLCPrerequisitePolicy, which degrades to its fail-closed branch when no
//     definition is available.
//   - a registry that cannot be constructed returns a fail-closed evaluator
//     that refuses every edge. The registry is the single source of the SDLC
//     check logic, so without it no binding can be verified. This is
//     effectively unreachable defensive code (NewPreconditionRegistry only
//     fails on a nil registry or a nil registered function), and it
//     deliberately does NOT abort plugin boot: buildServices keeps the same
//     shape it already uses for the analogous prerequisite-policy
//     construction, and the plugin remains able to serve every non-transition
//     operation.
func NewTaskPreconditionEvaluator(store storage.Store, definitions *service.WorkflowProcessDefinitionLookup) service.PreconditionEvaluator {
	registry, err := NewPreconditionRegistry(store)
	if err != nil {
		return func(_ context.Context, task *model.Task, from, to model.TaskStatus) error {
			return fmt.Errorf("precondition registry unavailable, cannot verify %s -> %s for task %s: %w",
				from, to, task.ID, model.ErrInvalid)
		}
	}
	return func(ctx context.Context, task *model.Task, from, to model.TaskStatus) error {
		if definitions == nil {
			return fmt.Errorf("process definition lookup unavailable, cannot verify %s -> %s for task %s: %w",
				from, to, task.ID, model.ErrInvalid)
		}
		definition, defErr := definitions.ProcessDefinitionForTask(ctx, task)
		if defErr != nil {
			return fmt.Errorf("resolving process definition for task %s: %w", task.ID, defErr)
		}
		if definition == nil {
			return fmt.Errorf("no process definition resolved for task %s: %w", task.ID, model.ErrInvalid)
		}
		return evaluateDefinitionPreconditions(ctx, registry, definition, task, string(from), string(to))
	}
}

// NewExecutionPreconditionEvaluator evaluates opaque execution edges against the
// definition snapshot already resolved for the state acknowledgment.
func NewExecutionPreconditionEvaluator(store storage.Store) service.ExecutionPreconditionEvaluator {
	registry, err := NewPreconditionRegistry(store)
	return func(ctx context.Context, task *model.Task, definition *process.ProcessDefinition, from, to string) error {
		if err != nil || definition == nil {
			return fmt.Errorf("execution precondition registry or definition unavailable: %w", model.ErrInvalid)
		}
		return evaluateDefinitionPreconditions(ctx, registry, definition, task, from, to)
	}
}

func evaluateDefinitionPreconditions(ctx context.Context, registry *process.PreconditionRegistry, definition *process.ProcessDefinition, task *model.Task, from, to string) error {
	processName := definition.Name
	if processName == "" {
		processName = model.TaskProcessName
	}
	subject := process.TransitionSubject{ID: task.ID, Status: from, Raw: task}
	for _, check := range service.MatchingPreconditionChecks(definition.Preconditions, from, to) {
		fn, err := registry.Lookup(processName, check)
		if err != nil {
			return fmt.Errorf("precondition %q is not registered for process %q: %w", check, processName, model.ErrInvalid)
		}
		if err := fn(ctx, subject); err != nil {
			return err
		}
	}
	return nil
}
