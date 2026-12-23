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
// explicit ad hoc run timeout cannot fit a gate the run will evaluate.
const ErrorKindAdhocDispatchTimeoutBelowGateLimit = "adhoc_dispatch_timeout_below_gate_limit"

// AdhocDerivedTimeoutMargin is the fixed headroom added to the larger of the
// configured fallback and the largest gate request limit when --timeout is
// omitted.
const AdhocDerivedTimeoutMargin = time.Minute

// AdhocRunTimeout is the reported effective run timeout for a dispatch whose
// value was derived from the selected gates. Durations are rendered as Go
// duration strings for text and JSON parity.
type AdhocRunTimeout struct {
	Effective string `json:"effective"`
	Source    string `json:"source"`
	Gate      string `json:"gate,omitempty"`
	Required  string `json:"required,omitempty"`
	Margin    string `json:"margin,omitempty"`
}

type adhocRunTimeout struct {
	effective time.Duration
	derived   bool
	source    string
	gate      string
	required  time.Duration
}

func (t adhocRunTimeout) report() *AdhocRunTimeout {
	if !t.derived {
		return nil
	}
	reported := &AdhocRunTimeout{Effective: t.effective.String(), Source: t.source, Gate: t.gate, Margin: AdhocDerivedTimeoutMargin.String()}
	if t.required > 0 {
		reported.Required = t.required.String()
	}
	return reported
}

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

// validateAdhocWorkflowGateContext validates the selected worker gate path,
// derives the default run timeout from the largest selected gate request limit
// (plus AdhocDerivedTimeoutMargin), and refuses an explicit run timeout shorter
// than that limit before any admission effect, claim or engine start.
func (s *Service) validateAdhocWorkflowGateContext(ctx context.Context, p *PreparedDispatch, contract executor.TaskContract) error {
	fallback := p.config.timeoutFallback()
	explicit := p.input.RunTimeout != nil
	if explicit {
		p.runTimeout = adhocRunTimeout{effective: *p.input.RunTimeout, source: "explicit"}
	} else {
		p.runTimeout = adhocRunTimeout{effective: fallback + AdhocDerivedTimeoutMargin, derived: true, source: "configured_fallback"}
	}
	gate, required, err := s.observeAdhocGateLimit(ctx, p.workflow, "adhoc", contract, p.rangePlan)
	if err != nil {
		return err
	}
	if !explicit {
		if required > 0 && required >= fallback {
			p.runTimeout.effective = required + AdhocDerivedTimeoutMargin
			p.runTimeout.source = "derived_from_gate"
			p.runTimeout.gate = gate
			p.runTimeout.required = required
		} else if required > 0 {
			p.runTimeout.required = required
		}
		return nil
	}
	if required > 0 && p.runTimeout.effective < required {
		return &adhocTimeoutBelowGateLimitError{Gate: gate, Required: required, Effective: p.runTimeout.effective}
	}
	return nil
}

// observeAdhocGateLimit returns the gate with the largest derived request limit
// among only the gates the selected run path evaluates.
func (s *Service) observeAdhocGateLimit(ctx context.Context, wf *executor.WorkflowSpec, placement string, contract executor.TaskContract, plan *worker.WorkflowRangePlan) (string, time.Duration, error) {
	if wf == nil || s.deps.GateContextValidator == nil {
		return "", 0, nil
	}
	def, err := wf.EffectiveDefinition()
	if err != nil {
		return "", 0, err
	}
	mode, err := executor.ExecutionModeForPlacement(placement, def, contract, wf.StartState, wf.TargetState)
	if err != nil {
		return "", 0, err
	}
	capture := &gateContextCapture{inner: s.deps.GateContextValidator}
	if err := worker.ValidateWorkerGateContext(ctx, def, wf.StartState, wf.TargetState, mode, plan, capture); err != nil {
		return "", 0, err
	}
	gate, required := largestGateRequestLimit(capture.def, capture.scope, capture.declarations)
	return gate, required, nil
}

func largestGateRequestLimit(def *process.ProcessDefinition, scope process.GateContextScope, declarations map[string]process.GateContextDeclaration) (string, time.Duration) {
	if def == nil || declarations == nil {
		return "", 0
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
	return gate, required
}
