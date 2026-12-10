package worker

import (
	"context"
	"fmt"
	"slices"
	"sort"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/process"
)

// PromptCapabilityObserver reports only the selected component's declarations.
// The validator belongs to the captured observation, not to mutable runner state.
type PromptCapabilityObserver interface {
	ObservePromptCapabilities(context.Context, []string) (map[string][]string, func(context.Context) error, error)
}
type GatePromptCapabilityObserver interface {
	ObserveGatePromptCapabilities(context.Context, []string) (map[string][]string, func(context.Context) error, error)
}

type promptObservation struct {
	support    process.PromptSupport
	validators []func(context.Context) error
}

func clonePromptCapabilities(in map[string][]string) map[string][]string {
	out := make(map[string][]string, len(in))
	for k, v := range in {
		out[k] = slices.Clone(v)
	}
	return out
}

func (w *WorkflowRunner) observePromptCapabilities(ctx context.Context, def *process.ProcessDefinition, ws *executor.Workspace, lease *executor.TaskLease) error {
	obs := &promptObservation{}
	components := map[string]bool{}
	gates := map[string]bool{}
	for _, b := range def.GateBindings {
		gates[b.Gate] = true
	}
	for _, state := range def.States {
		for _, p := range []*process.PromptSections{state.PromptSections, state.RetryPromptSections} {
			if p == nil {
				continue
			}
			for _, s := range p.Sections {
				for _, r := range s.Requires {
					if r.Scope == "provider" {
						components[r.Component] = true
					}
				}
			}
		}
	}
	keys := func(m map[string]bool) []string {
		out := make([]string, 0, len(m))
		for k := range m {
			out = append(out, k)
		}
		sort.Strings(out)
		return out
	}
	obs.support.BoundGates = keys(gates)
	capture := func(values map[string][]string, validate func(context.Context) error, err error) (map[string][]string, error) {
		if err != nil {
			return nil, err
		}
		for _, caps := range values {
			if len(caps) > 0 && validate == nil {
				return nil, fmt.Errorf("prompt capabilities require an observation validator")
			}
		}
		if validate != nil {
			obs.validators = append(obs.validators, validate)
		}
		return clonePromptCapabilities(values), nil
	}
	var err error
	if observer, ok := w.promptCtxExtractor.(PromptCapabilityObserver); ok && len(components) > 0 {
		obs.support.Providers, err = capture(observer.ObservePromptCapabilities(ctx, keys(components)))
		if err != nil {
			return fmt.Errorf("observe prompt providers: %w", err)
		}
	}
	if observer, ok := w.gateRunner.(GatePromptCapabilityObserver); ok && len(gates) > 0 {
		obs.support.Gates, err = capture(observer.ObserveGatePromptCapabilities(ctx, obs.support.BoundGates))
		if err != nil {
			return fmt.Errorf("observe prompt validators: %w", err)
		}
	}
	// Readiness has already validated acquisition identity and the retained
	// result path. Evidence carriage also needs a live workspace snapshot.
	if w.managedWorkspace && ws != nil && ws.ManagedIdentity != nil {
		obs.support.Run = append(obs.support.Run, "workspace:named-result-v1")
		if _, err := executor.CaptureWorkspaceGateSnapshot(ctx, ws, executor.ProvisionOptsFromLease(*lease).Lease, true); err != nil {
			return err
		}
		obs.support.Run = append(obs.support.Run, "workspace:managed-evidence-v1")
	}
	w.promptObservation = obs
	return w.validatePromptObservation(ctx)
}

func (w *WorkflowRunner) validatePromptObservation(ctx context.Context) error {
	if w.promptObservation == nil {
		return nil
	}
	for _, validate := range w.promptObservation.validators {
		if err := validate(ctx); err != nil {
			return fmt.Errorf("validate prompt observation: %w", err)
		}
	}
	return nil
}
func (w *WorkflowRunner) promptSupport() process.PromptSupport {
	if w.promptObservation == nil {
		return process.PromptSupport{}
	}
	return w.promptObservation.support
}
func (w *WorkflowRunner) selectedStatePrompt(def *process.ProcessDefinition, state string) string {
	s := def.States[state]
	return s.PromptSections.Select(s.PromptTemplate, w.promptSupport())
}
func (w *WorkflowRunner) selectedRetryPrompt(def *process.ProcessDefinition, workState, gateFrom string) string {
	for _, name := range []string{gateFrom, workState} {
		s := def.States[name]
		p := s.RetryPromptSections.Select(s.RetryPrompt, w.promptSupport())
		if p != "" {
			return p
		}
	}
	return ""
}
