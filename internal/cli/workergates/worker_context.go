package workergates

import (
	"context"
	"fmt"
	"reflect"

	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/process"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/plugin"
)

// ObserveGateContexts captures only the evaluator chosen by the execution route.
// Bundle metadata must be compared separately from component binding metadata.
func (a *PluginGateRunnerAdapter) ObserveGateContexts(ctx context.Context, names []string) (map[string]process.GateContextDeclaration, func(context.Context) error, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	declarations := map[string]process.GateContextDeclaration{}
	routes := map[string]string{}
	bindings := map[string]plugin.ComponentBinding{}
	locals := map[string]LocalGateRunner{}
	for _, name := range names {
		selected, _ := a.selectRoute(name)
		routes[name] = selected
		declaration := process.GateContextDeclaration{Name: name}
		if selected == "local" {
			locals[name] = a.localGates[name]
			declaration.Source = "registered local evaluator"
		}
		if selected == "gates" || selected == "review" {
			router := a.router.ComponentRouter()
			if err := router.ValidateBindings("worker gate context"); err != nil {
				return nil, nil, err
			}
			binding := router.Binding(selected)
			if err := binding.Validate(); err != nil {
				return nil, nil, err
			}
			bindings[selected] = binding
			declaration.Source = fmt.Sprintf("%s (%s; %s)", binding.Owner, binding.Source, selected)
			if selected == "gates" {
				declaration = router.WorkerGateDeclaration(name)
			}
		}
		declarations[name] = declaration
	}
	capturedDeclarations := map[string]process.GateContextDeclaration{}
	for name, declaration := range declarations {
		if declaration.WorkerContext != nil {
			copy := *declaration.WorkerContext
			declaration.WorkerContext = &copy
		}
		capturedDeclarations[name] = declaration
	}
	validate := func(ctx context.Context) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		for name, old := range routes {
			selected, _ := a.selectRoute(name)
			if selected != old {
				return &plugin.DaemonBindingsChangedError{Surface: "worker gate context", Reason: "selected evaluator changed"}
			}
			if selected == "local" && !reflect.DeepEqual(locals[name], a.localGates[name]) {
				return &plugin.DaemonBindingsChangedError{Surface: "worker gate context", Reason: "local evaluator changed"}
			}
			if selected == "gates" && !reflect.DeepEqual(capturedDeclarations[name], a.router.ComponentRouter().WorkerGateDeclaration(name)) {
				return &plugin.DaemonBindingsChangedError{Surface: "worker gate context", Reason: "selected gate declaration changed"}
			}
		}
		for component, old := range bindings {
			router := a.router.ComponentRouter()
			if err := router.ValidateBindings("worker gate context"); err != nil {
				return err
			}
			next := router.Binding(component)
			if !old.Same(next) {
				return &plugin.DaemonBindingsChangedError{Surface: "worker gate context", OldOwner: old.Owner, NewOwner: next.Owner, Reason: old.ChangeReason(next)}
			}
			if err := next.Validate(); err != nil {
				return err
			}
		}
		return nil
	}
	return declarations, validate, nil
}

// ObserveGateContext implements the explicitly injected worker validation port.
func (a *PluginGateRunnerAdapter) ObserveGateContext(ctx context.Context, def *process.ProcessDefinition, scope process.GateContextScope) (func(context.Context) error, error) {
	names := []string{}
	for _, i := range scope.Bindings {
		if def == nil || i < 0 || i >= len(def.GateBindings) {
			return nil, fmt.Errorf("invalid gate binding occurrence %d", i)
		}
		names = append(names, def.GateBindings[i].Gate)
	}
	if !scope.Worker {
		return nil, process.ValidateGateContext(def, nil, scope)
	}
	declarations, validate, err := a.ObserveGateContexts(ctx, names)
	if err != nil {
		return nil, err
	}
	if err := validate(ctx); err != nil {
		return nil, err
	}
	if err := process.ValidateGateContext(def, declarations, scope); err != nil {
		return nil, err
	}
	return validate, nil
}

func (a *PluginGateRunnerAdapter) ValidateGateContext(ctx context.Context, def *process.ProcessDefinition, scope process.GateContextScope) error {
	validate, err := a.ObserveGateContext(ctx, def, scope)
	if err != nil {
		return err
	}
	if validate != nil {
		return validate(ctx)
	}
	return nil
}

func (a *PluginGateRunnerAdapter) validateWorkerInput(ctx context.Context, names []string, output gate.StageOutput) error {
	switch input := output.Data.(type) {
	case worker.WorkflowGateInput:
	case *worker.WorkflowGateInput:
		if input == nil {
			return nil
		} // Ordinary evidence validation refuses nil pointers.
	default:
		return nil
	}
	def := &process.ProcessDefinition{}
	scope := process.GateContextScope{Worker: true, Source: "direct worker gate input"}
	for _, name := range names {
		scope.Bindings = append(scope.Bindings, len(def.GateBindings))
		def.GateBindings = append(def.GateBindings, process.GateBinding{Gate: name, From: output.Stage, To: "(direct call; edge not supplied)"})
	}
	if err := a.ValidateGateContext(ctx, def, scope); err != nil {
		// Preserve restart/cancellation errors; incompatibility is not unavailability.
		if _, ok := err.(*process.GateContextError); ok {
			return &gate.EvaluationError{Reason: "worker_context_unsupported", Err: err}
		}
		return err
	}
	return nil
}

var _ worker.GateContextValidator = (*PluginGateRunnerAdapter)(nil)
