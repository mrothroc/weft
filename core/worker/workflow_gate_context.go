package worker

import (
	"context"
	"fmt"
	"slices"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/process"
)

// GateContextValidator captures selected provider facts for one execution scope.
// Its returned check must preserve restart-required errors through later effects.
// Inject explicitly: gate wrappers need not expose metadata interfaces.
type GateContextValidator interface {
	ObserveGateContext(context.Context, *process.ProcessDefinition, process.GateContextScope) (func(context.Context) error, error)
}

func matchesGateBinding(binding process.GateBinding, from, to string, autoOnly bool) bool {
	return binding.From == from && binding.To == to && (!autoOnly || binding.Auto)
}
func bindingOccurrences(def *process.ProcessDefinition, from, to string, autoOnly bool) []int {
	var indexes []int
	for i, binding := range def.GateBindings {
		if matchesGateBinding(binding, from, to, autoOnly) {
			indexes = append(indexes, i)
		}
	}
	return indexes
}
func namesForBindings(def *process.ProcessDefinition, indexes []int) []string {
	var names []string
	for _, i := range indexes {
		names = append(names, def.GateBindings[i].Gate)
	}
	return names
}

// workerGateScope follows the same selected successful continuation as execution.
// It does not predict opaque artifact receipts or explore unrelated branches.
func workerGateScope(ctx context.Context, def *process.ProcessDefinition, start, target string, mode executor.ExecutionMode, plan *WorkflowRangePlan) (process.GateContextScope, error) {
	scope := process.GateContextScope{Worker: true, Start: start, Target: target}
	if def == nil {
		return scope, fmt.Errorf("workflow is required for worker gate context")
	}
	if start == "" {
		start = def.Initial
	}
	if plan != nil {
		target = plan.Range.End
	}
	if target == "" {
		target = findFirstTerminal(def)
	}
	scope.Start, scope.Target, scope.Source = start, target, def.Name
	if err := refuseUnknownWorkflowState("", def, start, "start"); err != nil {
		return scope, err
	}
	if err := refuseUnknownWorkflowState("", def, target, "target"); err != nil {
		return scope, err
	}
	sm := process.NewStateMachine(def)
	work := def.WorkStates()
	seen := map[string]bool{}
	for current := start; current != target && !seen[current]; {
		if err := ctx.Err(); err != nil {
			return scope, err
		}
		seen[current] = true
		state := def.States[current]
		if state.Terminal || (current != start && stateEscalationHandler(def, current) != "") {
			break
		}
		if work[current] {
			if state.ArtifactHook != nil {
				break
			}
			_, from, to, found := selectWorkflowWorkGate(def, sm, plan, current, mode)
			if found {
				scope.Bindings = append(scope.Bindings, bindingOccurrences(def, from, to, false)...)
				current = to
				continue
			}
		}
		next, ok := selectWorkflowSuccessor(def, sm, plan, current, target)
		if !ok {
			break
		} // Preserve the runtime's existing route refusal.
		if !work[current] {
			indexes, err := automaticBindings(def, current, next, plan)
			if err != nil {
				return scope, err
			}
			scope.Bindings = append(scope.Bindings, indexes...)
		}
		current = next
	}
	return scope, nil
}

// ValidateWorkerGateContext is shared by dispatch preflight and execution load.
func ValidateWorkerGateContext(ctx context.Context, def *process.ProcessDefinition, start, target string, mode executor.ExecutionMode, plan *WorkflowRangePlan, validator GateContextValidator) error {
	if validator == nil && !hasBindingOptions(def) {
		return nil
	}
	scope, err := workerGateScope(ctx, def, start, target, mode, plan)
	if err != nil {
		return err
	}
	if validator == nil {
		return process.ValidateGateContext(def, nil, scope)
	}
	scope.LoadPolicy = true
	validate, err := validator.ObserveGateContext(ctx, def, scope)
	if err != nil {
		return err
	}
	if validate != nil {
		return validate(ctx)
	}
	return nil
}
func (w *WorkflowRunner) SetGateContextValidator(validator GateContextValidator) {
	w.gateContextValidator = validator
}
func (w *WorkerLoop) SetGateContextValidator(validator GateContextValidator) {
	w.workflowRunner.SetGateContextValidator(validator)
}
func (w *WorkflowRunner) validateGateContextObservations(ctx context.Context) error {
	for _, validate := range w.gateContextChecks {
		if err := validate(ctx); err != nil {
			return err
		}
	}
	return nil
}
func (w *WorkflowRunner) observeGateScope(ctx context.Context, def *process.ProcessDefinition, scope process.GateContextScope) error {
	if err := w.validateGateContextObservations(ctx); err != nil {
		return err
	}
	if w.gateContextValidator == nil {
		return process.ValidateGateContext(def, nil, scope)
	}
	if w.gateContextObserved == nil {
		w.gateContextObserved = map[int]bool{}
	}
	var unseen []int
	for _, i := range scope.Bindings {
		if !w.gateContextObserved[i] {
			unseen = append(unseen, i)
		}
	}
	if len(unseen) == 0 && !scope.LoadPolicy {
		return nil
	}
	scope.Bindings = unseen
	validate, err := w.gateContextValidator.ObserveGateContext(ctx, def, scope)
	if err != nil {
		return err
	}
	if validate != nil {
		if err := validate(ctx); err != nil {
			return err
		}
		w.gateContextChecks = append(w.gateContextChecks, validate)
	}
	for _, i := range unseen {
		w.gateContextObserved[i] = true
	}
	return nil
}
func (w *WorkflowRunner) observeWorkerGateContext(ctx context.Context, def *process.ProcessDefinition, start, target string, mode executor.ExecutionMode) error {
	if w.gateContextValidator == nil && !hasBindingOptions(def) {
		return nil
	}
	scope, err := workerGateScope(ctx, def, start, target, mode, w.rangePlan)
	if err != nil {
		return err
	}
	scope.LoadPolicy = w.gateContextObserved == nil
	scope.RunDeadline, _ = ctx.Deadline()
	return w.observeGateScope(ctx, def, scope)
}
func hasBindingOptions(def *process.ProcessDefinition) bool {
	return def != nil && slices.ContainsFunc(def.GateBindings, func(b process.GateBinding) bool { return len(b.Options) > 0 })
}

// Full runs historically stop at the first automatic gate. Refuse a
// configured occurrence that would otherwise silently go unevaluated.
func automaticBindings(def *process.ProcessDefinition, from, to string, plan *WorkflowRangePlan) ([]int, error) {
	indexes := bindingOccurrences(def, from, to, true)
	for pos, i := range indexes {
		if plan == nil && pos > 0 && len(def.GateBindings[i].Options) > 0 {
			return nil, fmt.Errorf("gate_bindings[%d] %q on %q -> %q is shadowed by the first automatic binding", i, def.GateBindings[i].Gate, from, to)
		}
	}
	return indexes, nil
}

type gateSequencePlan struct {
	state    string
	bindings []WorkflowGateBinding
}

func (p *gateSequencePlan) configured() bool {
	return p != nil && slices.ContainsFunc(p.bindings, func(b WorkflowGateBinding) bool { return len(b.Options) > 0 })
}
func (p *gateSequencePlan) names() []string {
	if p == nil {
		return nil
	}
	names := make([]string, len(p.bindings))
	for i, b := range p.bindings {
		names[i] = b.Gate
	}
	return names
}

func (w *WorkflowRunner) observeGateEdge(ctx context.Context, def *process.ProcessDefinition, lease *executor.TaskLease, state string, indexes []int, names []string) (*gateSequencePlan, error) {
	if len(indexes) != len(names) {
		return nil, fmt.Errorf("workflow gate sequence does not match the selected edge")
	}
	scope := process.GateContextScope{Worker: true, Source: def.Name, Bindings: indexes}
	if lease.Workflow != nil {
		scope.Start = lease.Workflow.StartState
		scope.Target = w.rangeTarget(lease.Workflow.TargetState)
	}
	plan := &gateSequencePlan{state: state}
	seen := map[string]bool{}
	for pos, i := range indexes {
		b := def.GateBindings[i]
		if b.Gate != names[pos] || seen[b.Gate] {
			return nil, fmt.Errorf("gate_bindings[%d] does not uniquely match %q", i, names[pos])
		}
		seen[b.Gate] = true
		plan.bindings = append(plan.bindings, WorkflowGateBinding{Index: i, From: b.From, To: b.To, Gate: b.Gate, Options: slices.Clone(b.Options)})
	}
	return plan, w.observeGateScope(ctx, def, scope)
}
