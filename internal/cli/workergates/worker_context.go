package workergates

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/plugin/transport"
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
	_, validate, err := a.ObserveGateContextDeclarations(ctx, def, scope)
	return validate, err
}

// ObserveGateContextDeclarations is the declaration-carrying form of
// ObserveGateContext. Dispatch admission reads the selected evaluators'
// derived request limits from the same capture that validates the run, so the
// refusal and the runtime deadline check can never disagree about the gates.
func (a *PluginGateRunnerAdapter) ObserveGateContextDeclarations(ctx context.Context, def *process.ProcessDefinition, scope process.GateContextScope) (map[string]process.GateContextDeclaration, func(context.Context) error, error) {
	names := []string{}
	for _, i := range scope.Bindings {
		if def == nil || i < 0 || i >= len(def.GateBindings) {
			return nil, nil, fmt.Errorf("invalid gate binding occurrence %d", i)
		}
		names = append(names, def.GateBindings[i].Gate)
	}
	if !scope.Worker {
		return nil, nil, process.ValidateGateContext(def, nil, scope)
	}
	if scope.LoadPolicy && def != nil {
		// A successful path walk can stop at an artifact hook before it
		// sees the binding. Preflight policy for the entire loaded definition.
		seen := make(map[string]bool)
		for _, name := range names {
			seen[name] = true
		}
		for _, b := range def.GateBindings {
			if seen[b.Gate] {
				continue
			}
			seen[b.Gate] = true
			if route, _ := a.selectRoute(b.Gate); route == "gates" && a.router.ComponentRouter().WorkerGateDeclaration(b.Gate).ValidateEvaluationPolicy {
				names = append(names, b.Gate)
			}
		}
	}
	return a.checkBindingsWithDeclarations(ctx, names, scope, func(decls map[string]process.GateContextDeclaration, call process.BindingValidator) error {
		return process.ValidateGateBindings(def, decls, scope, call)
	})
}

func (a *PluginGateRunnerAdapter) checkBindings(ctx context.Context, names []string, scope process.GateContextScope, check func(map[string]process.GateContextDeclaration, process.BindingValidator) error) (func(context.Context) error, error) {
	_, validate, err := a.checkBindingsWithDeclarations(ctx, names, scope, check)
	return validate, err
}

// Recheck the captured selection even when validation failed. A restart,
// lease loss or parent cancellation takes precedence over a configuration error.
func (a *PluginGateRunnerAdapter) checkBindingsWithDeclarations(ctx context.Context, names []string, scope process.GateContextScope, check func(map[string]process.GateContextDeclaration, process.BindingValidator) error) (map[string]process.GateContextDeclaration, func(context.Context) error, error) {
	declarations, validate, err := a.ObserveGateContexts(ctx, names)
	if err != nil {
		return nil, nil, err
	}
	if err := validate(ctx); err != nil {
		return nil, nil, err
	}
	// Option checks and policy preflight use the same owner and lease fences.
	var fatal error
	guarded := func(call func() error) error {
		if fatal = validate(ctx); fatal != nil {
			return fatal
		}
		err := call()
		if fatal = executor.LeaseLossFromContext(ctx); fatal != nil {
			return fatal
		}
		if fatal = validate(ctx); fatal != nil {
			return fatal
		}
		if plugin.IsDaemonRestartRequired(err) || errors.Is(err, executor.ErrLeaseLost) {
			fatal = err
		}
		return err
	}
	checked := map[string]bool{}
	for _, name := range names {
		d := declarations[name]
		if checked[name] || d.EvaluationTimeout == 0 {
			continue
		}
		checked[name] = true
		if !scope.RunDeadline.IsZero() {
			available, required := time.Until(scope.RunDeadline), transport.GateRequestLimit(d.EvaluationTimeout)
			if available < required {
				return nil, nil, fmt.Errorf("gate %q requires %s, worker run has %s remaining", name, required, available)
			}
		}
		if scope.LoadPolicy && d.ValidateEvaluationPolicy {
			err := guarded(func() error {
				return plugin.ValidateGatePolicy(ctx, a.router.ComponentRouter(), name, d.EvaluationTimeout)
			})
			if err != nil {
				return nil, nil, fmt.Errorf("gate %q evaluation policy: %w", name, err)
			}
		}
	}
	err = check(declarations, func(_ int, b process.GateBinding) error {
		return guarded(func() error { return plugin.ValidateGateBinding(ctx, a.router.ComponentRouter(), b.Gate, b.Options) })
	})
	if fatal != nil {
		return nil, nil, fatal
	}
	if err != nil {
		return nil, nil, err
	}
	return declarations, validate, nil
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

func (a *PluginGateRunnerAdapter) validateWorkerInput(ctx context.Context, names []string, output gate.StageOutput) (func(context.Context) error, error) {
	var binding *worker.WorkflowGateBinding
	switch input := output.Data.(type) {
	case worker.WorkflowGateInput:
		binding = input.Binding
	case *worker.WorkflowGateInput:
		if input == nil {
			return nil, nil
		}
		binding = input.Binding
	default:
		return nil, nil
	}
	scope := process.GateContextScope{Worker: true, Source: "direct worker gate input"}
	scope.RunDeadline, _ = ctx.Deadline()
	var validate func(context.Context) error
	var err error
	if binding != nil {
		if len(names) != 1 || names[0] != binding.Gate || binding.Index < 0 || strings.TrimSpace(binding.From) == "" || strings.TrimSpace(binding.To) == "" || len(binding.Options) == 0 {
			return nil, &gate.EvaluationError{Reason: "worker_context_unsupported", Err: fmt.Errorf("invalid gate_bindings[%d] %q on %q -> %q for selected gate", binding.Index, binding.Gate, binding.From, binding.To)}
		}
		b := process.GateBinding{Gate: binding.Gate, From: binding.From, To: binding.To, Options: binding.Options}
		scope.Start, scope.Target = b.From, b.To
		validate, err = a.checkBindings(ctx, names, scope, func(decls map[string]process.GateContextDeclaration, call process.BindingValidator) error {
			return process.ValidateGateOccurrence(binding.Index, b, decls[b.Gate], scope, call)
		})
	} else {
		def := &process.ProcessDefinition{}
		for _, name := range names {
			scope.Bindings = append(scope.Bindings, len(def.GateBindings))
			def.GateBindings = append(def.GateBindings, process.GateBinding{Gate: name, From: output.Stage, To: "(direct call; edge not supplied)"})
		}
		validate, err = a.ObserveGateContext(ctx, def, scope)
	}
	if _, ok := err.(*process.GateContextError); ok {
		return nil, &gate.EvaluationError{Reason: "worker_context_unsupported", Err: err}
	}
	return validate, err
}

var _ worker.GateContextValidator = (*PluginGateRunnerAdapter)(nil)
