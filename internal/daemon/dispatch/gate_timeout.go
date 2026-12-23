package dispatch

import (
	"context"
	"fmt"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/process"
	"wefthq.dev/weft/core/worker"
)

// ErrorKindAdhocDispatchTimeoutBelowGateLimit names an admission refusal whose
// effective ad hoc run timeout cannot fit a gate the run will evaluate.
const ErrorKindAdhocDispatchTimeoutBelowGateLimit = "adhoc_dispatch_timeout_below_gate_limit"

type adhocTimeoutBelowGateLimitError struct {
	Gate      string
	Required  time.Duration
	Effective time.Duration
}

func (e *adhocTimeoutBelowGateLimitError) Error() string {
	return fmt.Sprintf("effective run timeout %s is shorter than gate %q requires %s", e.Effective, e.Gate, e.Required)
}

func (e *adhocTimeoutBelowGateLimitError) ReasonCode() string {
	return ErrorKindAdhocDispatchTimeoutBelowGateLimit
}

type gateContextDeclarationsValidator interface {
	ObserveGateContextDeclarations(context.Context, *process.ProcessDefinition, process.GateContextScope) (map[string]process.GateContextDeclaration, func(context.Context) error, error)
}

// gateContextCapture retains the scope and selected declarations from the same
// validation the worker performs, without making declaration reporting a new
// mandatory validator capability.
type gateContextCapture struct {
	inner        worker.GateContextValidator
	def          *process.ProcessDefinition
	scope        process.GateContextScope
	declarations map[string]process.GateContextDeclaration
}

func (c *gateContextCapture) ObserveGateContext(ctx context.Context, def *process.ProcessDefinition, scope process.GateContextScope) (func(context.Context) error, error) {
	c.def, c.scope = def, scope
	if validator, ok := c.inner.(gateContextDeclarationsValidator); ok {
		declarations, validate, err := validator.ObserveGateContextDeclarations(ctx, def, scope)
		c.declarations = declarations
		return validate, err
	}
	return c.inner.ObserveGateContext(ctx, def, scope)
}

// validateAdhocWorkflowGateContext validates the selected worker gate path and
// refuses an effective run timeout shorter than the largest gate request limit
// before any admission effect or task claim.
func (s *Service) validateAdhocWorkflowGateContext(ctx context.Context, p *PreparedDispatch, contract executor.TaskContract) error {
	effective := p.config.timeoutFallback()
	if p.input.RunTimeout != nil {
		effective = *p.input.RunTimeout
	}
	return s.validateWorkflowGateContextWithRunTimeout(ctx, p.workflow, "adhoc", contract, p.rangePlan, effective, true)
}

func (s *Service) validateWorkflowGateContextWithRunTimeout(ctx context.Context, wf *executor.WorkflowSpec, placement string, contract executor.TaskContract, plan *worker.WorkflowRangePlan, effectiveRunTimeout time.Duration, checkRunTimeout bool) error {
	if wf == nil || s.deps.GateContextValidator == nil {
		return nil
	}
	def, err := wf.EffectiveDefinition()
	if err != nil {
		return err
	}
	mode, err := executor.ExecutionModeForPlacement(placement, def, contract, wf.StartState, wf.TargetState)
	if err != nil {
		return err
	}
	capture := &gateContextCapture{inner: s.deps.GateContextValidator}
	if err := worker.ValidateWorkerGateContext(ctx, def, wf.StartState, wf.TargetState, mode, plan, capture); err != nil {
		return err
	}
	if !checkRunTimeout || capture.declarations == nil {
		return nil
	}
	return validateGateRunTimeout(capture.def, capture.scope, capture.declarations, effectiveRunTimeout)
}

// validateGateRunTimeout compares the effective run timeout with the largest
// derived request limit among only the gates the selected run path evaluates.
func validateGateRunTimeout(def *process.ProcessDefinition, scope process.GateContextScope, declarations map[string]process.GateContextDeclaration, effective time.Duration) error {
	if def == nil {
		return nil
	}
	var gate string
	var required time.Duration
	seen := map[string]bool{}
	for _, index := range scope.Bindings {
		if index < 0 || index >= len(def.GateBindings) {
			continue
		}
		name := def.GateBindings[index].Gate
		if seen[name] {
			continue
		}
		seen[name] = true
		declaration := declarations[name]
		if declaration.EvaluationTimeout <= 0 {
			continue
		}
		if limit := transport.GateRequestLimit(declaration.EvaluationTimeout); limit > required {
			gate, required = name, limit
		}
	}
	if required > 0 && effective < required {
		return &adhocTimeoutBelowGateLimitError{Gate: gate, Required: required, Effective: effective}
	}
	return nil
}
