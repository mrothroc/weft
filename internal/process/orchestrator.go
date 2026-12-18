package process

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"

	"wefthq.dev/weft/core/executor"
	coreresult "wefthq.dev/weft/core/result"
)

// GateRouteRequest contains the parameters for routing a gate evaluation
// through the plugin system.
type GateRouteRequest struct {
	GateName   string
	ReviewType string
	Root       string
	Artifact   any
	// Disputes carries the admitted finding disputes for this exact gate
	// binding. It is optional and sits alongside the artifact, never inside it.
	Disputes []executor.GateDispute
}

// GateRouter is the interface for routing gate evaluations through the plugin
// system. When configured through OrchestratorDeps.GateRouter, RunGate checks
// HasReviewProvider first; if true, it delegates to EvaluateGate. If false (or
// if no GateRouter is configured), RunGate falls back to direct gate invocation.
//
// The name "GateRouter" refers to gate evaluations from the process-engine
// perspective; the underlying plugin-transport component it dispatches to is
// "review" (cloud reviews), not the local-SDLC "gates" activation signal.
//
// EvaluateGate returns *coreresult.Result (the domain-neutral wire envelope)
// rather than the legacy *internal/gate.Result.
// internal/process must not import plugin DTOs (test/integration/import_graph_test.go),
// so the boundary type is core-level. Plugin-aware decoding into the rich
// SDLC envelope happens in plugin-side adapters (review.FromCoreResult).
// The orchestrator's own RunGate / RouteGate methods also return
// *coreresult.Result end-to-end; any rich-envelope lifting (e.g. into
// pluginreview.ReviewResult) happens in plugin-side adapters such as
// GateService and app.RunCodeReview.
type GateRouter interface {
	// HasReviewProvider reports whether any active plugin provides cloud-review
	// evaluation via the "review" plugin-transport component.
	HasReviewProvider() bool
	// EvaluateGate sends a gate evaluation request through the plugin system
	// and returns the result.
	EvaluateGate(ctx context.Context, req *GateRouteRequest) (*coreresult.Result, error)
}

// PreconditionRouteRequest carries the parameters for routing a transition's
// matching precondition checks to an out-of-process evaluator (e.g. the
// weft-local plugin subprocess over the daemon stdio component). The
// Subject is the neutral TransitionSubject — the evaluator reloads any
// domain-specific data it needs from its own canonical store rather than
// trusting host-supplied fields.
type PreconditionRouteRequest struct {
	ProcessName string
	From        string
	To          string
	// Checks are the precondition names bound to this from→to transition in
	// the process definition (def.Preconditions). The evaluator runs exactly
	// these checks, in order, and stops at the first failure.
	Checks  []string
	Subject TransitionSubject
}

// PreconditionDecision is the result of a routed precondition evaluation.
// Allow=false expresses a business denial (a precondition failed) — NOT a
// protocol error. Reason holds the human-readable denial message; Violations
// carries the structured findings.
type PreconditionDecision struct {
	Allow      bool
	Reason     string
	Violations []coreresult.Violation
}

// PreconditionRouter routes a transition's matching precondition checks to an
// out-of-process evaluator. When configured through
// OrchestratorDeps.PreconditionRouter, RequestTransition delegates precondition
// evaluation to it instead of looking the checks up in the in-process
// PreconditionRegistry.
//
// This is the precondition analogue of GateRouter: it lets the host run an
// Orchestrator with an EMPTY PreconditionRegistry and have store-backed
// precondition checks (which require domain storage the host must not import)
// executed plugin-side over the protocol. The daemon scheduler path uses this
// so the host scheduler driver stays domain-neutral (no plugins/weft-local
// import) — see internal/cli/daemon_transition_plugin_backend.go and
// docs/daemon-scheduler-protocol.md (scheduler_evaluate_transition).
type PreconditionRouter interface {
	// EvaluatePreconditions runs the requested precondition checks for a
	// transition candidate and returns the decision. A returned error is an
	// evaluator/transport failure (e.g. unknown precondition, store error);
	// a business denial is expressed as PreconditionDecision{Allow:false}.
	EvaluatePreconditions(ctx context.Context, req *PreconditionRouteRequest) (*PreconditionDecision, error)
}

// TransitionDecision is the result of an orchestrated transition check.
//
// Violations is typed on the domain-neutral coreresult.Violation rather than
// the legacy internal/gate.Finding so this site no longer
// references internal/gate. The Findings field is unused by current
// production code paths; the orchestrator never populates it. Plugin-aware
// callers that need the rich SDLC envelope decode it from a separate
// gate-evaluation path (RunGate / EvaluateGateJSON), not via TransitionDecision.
type TransitionDecision struct {
	Allow            bool
	Reason           string
	Violations       []coreresult.Violation
	Hint             string
	EscalationTarget string // engine to escalate to (populated by caller on gate rejection)
}

// Orchestrator composes the process engine components to evaluate transitions.
// It coordinates the StateMachine, PreconditionRegistry, GateRegistry, and
// HintResolver to produce a single TransitionDecision for any requested
// status change. The HintResolver is nil-safe.
// LocalGateFunc runs a gate locally. Returns (result, handled, err).
// If handled is false, the orchestrator falls through to cloud routing.
//
// LocalGateFunc returns *coreresult.Result (the domain-neutral envelope).
// The orchestrator's RunGate / RouteGate methods also return
// *coreresult.Result end-to-end; plugin-side adapters lift the neutral
// envelope into rich review types when needed.
type LocalGateFunc func(ctx context.Context, gateName string, artifact any) (*coreresult.Result, bool, error)

type Orchestrator struct {
	sm              *StateMachine
	preconditions   *PreconditionRegistry
	gates           *GateRegistry
	hints           *HintResolver
	def             *ProcessDefinition
	gateRouter      GateRouter
	executorLister  ExecutorLister
	localGateRunner LocalGateFunc
	preconditionRtr PreconditionRouter
}

// OrchestratorDeps names all construction-time dependencies for Orchestrator.
type OrchestratorDeps struct {
	// Def is required and supplies the process definition being orchestrated.
	Def *ProcessDefinition
	// SM is required and validates legal state transitions for Def.
	SM *StateMachine
	// Preconditions is required and evaluates in-process transition checks.
	Preconditions *PreconditionRegistry
	// Gates is required and evaluates or classifies in-process gate checks.
	Gates *GateRegistry
	// Hints is optional; nil disables hint resolution.
	Hints *HintResolver
	// GateRouter is optional and routes gate evaluations through a plugin provider.
	GateRouter GateRouter
	// LocalGateRunner is optional and handles local-only gates before cloud routing.
	LocalGateRunner LocalGateFunc
	// PreconditionRouter is optional and routes transition preconditions out-of-process.
	PreconditionRouter PreconditionRouter
	// ExecutorLister is optional and supplies executor profiles for escalation.
	ExecutorLister ExecutorLister
}

// NewOrchestratorFromDeps creates an Orchestrator from named construction-time
// dependencies. Required dependencies return descriptive errors when missing;
// optional dependencies may be nil.
func NewOrchestratorFromDeps(deps OrchestratorDeps) (*Orchestrator, error) {
	if deps.Def == nil {
		return nil, fmt.Errorf("process.NewOrchestratorFromDeps: Def (*ProcessDefinition) is required")
	}
	if deps.SM == nil {
		return nil, fmt.Errorf("process.NewOrchestratorFromDeps: SM (*StateMachine) is required")
	}
	if deps.Preconditions == nil {
		return nil, fmt.Errorf("process.NewOrchestratorFromDeps: Preconditions (*PreconditionRegistry) is required")
	}
	if deps.Gates == nil {
		return nil, fmt.Errorf("process.NewOrchestratorFromDeps: Gates (*GateRegistry) is required")
	}
	return &Orchestrator{
		sm:              deps.SM,
		preconditions:   deps.Preconditions,
		gates:           deps.Gates,
		hints:           deps.Hints,
		def:             deps.Def,
		gateRouter:      deps.GateRouter,
		executorLister:  deps.ExecutorLister,
		localGateRunner: deps.LocalGateRunner,
		preconditionRtr: deps.PreconditionRouter,
	}, nil
}

// NewOrchestrator creates an Orchestrator from the process components.
// The hints parameter may be nil; hint resolution will be skipped.
//
// The trailing `stores PreconditionStores` parameter was removed in an earlier
// refactor. Plugins now register preconditions as closures over their own
// dependencies (see pluginruntime.PreconditionConfig.Provider). The
// orchestrator only dispatches to those closures; it never carries
// domain-specific store state.
//
// NewOrchestrator panics descriptively if any mandatory dependency
// (def, sm, preconditions, gates) is nil. A nil dep would silently be accepted
// at construction and then panic at the first transition request with a useless
// nil-pointer trace. Fail-fast at construction keeps wiring bugs from
// masquerading as runtime gate failures. The hints parameter remains optional.
func NewOrchestrator(
	def *ProcessDefinition,
	sm *StateMachine,
	preconditions *PreconditionRegistry,
	gates *GateRegistry,
	hints *HintResolver,
) *Orchestrator {
	if def == nil {
		panic("process.NewOrchestrator: def (*ProcessDefinition) is required and must not be nil")
	}
	if sm == nil {
		panic("process.NewOrchestrator: sm (*StateMachine) is required and must not be nil")
	}
	if preconditions == nil {
		panic("process.NewOrchestrator: preconditions (*PreconditionRegistry) is required and must not be nil")
	}
	if gates == nil {
		panic("process.NewOrchestrator: gates (*GateRegistry) is required and must not be nil")
	}
	orch, err := NewOrchestratorFromDeps(OrchestratorDeps{
		Def:           def,
		SM:            sm,
		Preconditions: preconditions,
		Gates:         gates,
		Hints:         hints,
	})
	if err != nil {
		panic(err)
	}
	return orch
}

// RequestTransition evaluates whether a manual transition from task.Status to
// toStatus is allowed. The evaluation order is:
//
//  1. StateMachine edge validation
//  2. Precondition checks (all matching bindings must pass)
//  3. Gate binding check (auto-gated transitions are rejected; advisory gates allow)
//  4. Hint resolution (nil-safe)
//
// Returns a non-nil error only for internal failures (e.g., unknown precondition name).
// A denied transition is expressed as Allow=false with a Reason, not as an error.
func (o *Orchestrator) RequestTransition(ctx context.Context, entity any, toStatus string) (*TransitionDecision, error) {
	subject, err := transitionSubjectFrom(entity)
	if err != nil {
		return nil, err
	}
	fromStatus := subject.Status

	// Step 1: Check state machine edge validity.
	if !o.sm.IsLegalTransition(fromStatus, toStatus) {
		return &TransitionDecision{
			Allow:  false,
			Reason: fmt.Sprintf("transition %s\u2192%s is not allowed by the process definition", fromStatus, toStatus),
		}, nil
	}

	// Step 2: Run all matching preconditions.
	//
	// Collect the precondition names bound to this from→to edge. When a
	// PreconditionRouter is configured, the checks are evaluated out-of-process
	// (the host runs an empty in-process registry and the store-backed
	// checks execute plugin-side over the protocol — the daemon scheduler
	// path). Otherwise they run against the in-process registry verbatim
	// (pre-router behavior preserved).
	var matchingChecks []string
	for _, p := range o.def.Preconditions {
		if p.From == fromStatus && p.To == toStatus {
			matchingChecks = append(matchingChecks, p.Check)
		}
	}

	if o.preconditionRtr != nil {
		if len(matchingChecks) > 0 {
			decision, err := o.preconditionRtr.EvaluatePreconditions(ctx, &PreconditionRouteRequest{
				ProcessName: o.def.Name,
				From:        fromStatus,
				To:          toStatus,
				Checks:      matchingChecks,
				Subject:     subject,
			})
			if err != nil {
				return nil, fmt.Errorf("routing preconditions: %w", err)
			}
			if decision == nil {
				return nil, fmt.Errorf("precondition router returned nil decision for %s→%s", fromStatus, toStatus)
			}
			if !decision.Allow {
				return &TransitionDecision{
					Allow:      false,
					Reason:     decision.Reason,
					Violations: decision.Violations,
				}, nil
			}
		}
	} else {
		for _, check := range matchingChecks {
			fn, err := o.preconditions.Lookup(o.def.Name, check)
			if err != nil {
				return nil, fmt.Errorf("precondition lookup: %w", err)
			}
			if err := fn(ctx, subject); err != nil {
				return &TransitionDecision{
					Allow:  false,
					Reason: err.Error(),
				}, nil
			}
		}
	}

	// Step 3: Check gate bindings.
	for _, gb := range o.def.GateBindings {
		if gb.From == fromStatus && gb.To == toStatus {
			if gb.Auto {
				return &TransitionDecision{
					Allow:  false,
					Reason: fmt.Sprintf("transition %s\u2192%s is auto-gated by %q; run the gate instead of requesting the transition directly", fromStatus, toStatus, gb.Gate),
				}, nil
			}
			// auto:false means the gate is advisory only; the transition is allowed.
		}
	}

	// Step 4: Resolve hint (nil-safe).
	var hint string
	if o.hints != nil {
		hint = o.hints.Resolve("transition."+toStatus, map[string]string{
			"task_id": subject.ID,
		})
	}

	return &TransitionDecision{
		Allow: true,
		Hint:  hint,
	}, nil
}

func transitionSubjectFrom(entity any) (TransitionSubject, error) {
	if subject, ok := entity.(TransitionSubject); ok {
		return subject, nil
	}
	if subject, ok := entity.(*TransitionSubject); ok && subject != nil {
		return *subject, nil
	}
	v := reflect.ValueOf(entity)
	if !v.IsValid() {
		return TransitionSubject{}, fmt.Errorf("transition subject is nil")
	}
	if v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return TransitionSubject{}, fmt.Errorf("transition subject is nil")
		}
		v = v.Elem()
	}
	if v.Kind() != reflect.Struct {
		return TransitionSubject{}, fmt.Errorf("transition subject must be a struct or TransitionSubject, got %T", entity)
	}
	id := stringField(v, "ID")
	status := stringField(v, "Status")
	if id == "" {
		return TransitionSubject{}, fmt.Errorf("transition subject missing ID")
	}
	if status == "" {
		return TransitionSubject{}, fmt.Errorf("transition subject %q missing Status", id)
	}
	return TransitionSubject{ID: id, Status: status, Raw: entity}, nil
}

func stringField(v reflect.Value, name string) string {
	f := v.FieldByName(name)
	if !f.IsValid() {
		return ""
	}
	switch f.Kind() {
	case reflect.String:
		return f.String()
	default:
		if f.CanInterface() {
			return fmt.Sprint(f.Interface())
		}
		return ""
	}
}

// ResolveHint returns an interpolated hint for the given action key.
// Returns empty string if no hint is configured or HintResolver is nil.
func (o *Orchestrator) ResolveHint(key string, vars map[string]string) string {
	if o.hints == nil {
		return ""
	}
	return o.hints.Resolve(key, vars)
}

// Params returns the process definition's operational parameters.
func (o *Orchestrator) Params() ProcessParams {
	return o.def.Params
}

// GateNames returns the unique gate names from all gate bindings in the
// process definition. Useful for constructing a default TaskContract.
func (o *Orchestrator) GateNames() []string {
	seen := make(map[string]bool)
	var names []string
	for _, gb := range o.def.GateBindings {
		if !seen[gb.Gate] {
			seen[gb.Gate] = true
			names = append(names, gb.Gate)
		}
	}
	return names
}

// CheckEscalation evaluates escalation policies for a gate failure.
// Returns an EscalationDecision indicating whether to dispatch to a different engine.
// Returns an empty (non-triggered) decision if no policies match or no executor
// lister is configured.
func (o *Orchestrator) CheckEscalation(gateName string, attemptCount int, currentEngine string) EscalationDecision {
	return ResolveEscalation(o.def.Escalations, gateName, attemptCount, currentEngine, o.executorLister)
}

// RunGate executes a named gate against an artifact. The routing logic is:
//
//  1. Cloud-only gates (code-review, design-review, plan-review) always route
//     through the GateRouter. If no cloud provider is available, they return
//     an error rather than silently falling back.
//  2. For deterministic gates, if a GateRouter is configured and has a gate provider,
//     the evaluation is routed through the plugin system.
//  3. Otherwise, deterministic gates fall back to a placeholder neutral
//     envelope.
//
// Returns the domain-neutral *coreresult.Result so internal/process has no
// dependency on internal/gate or any plugin DTO. Plugin-side callers
// (GateService) lift the envelope into the rich review.ReviewResult via
// review.FromCoreResult.
func (o *Orchestrator) RunGate(ctx context.Context, gateName string, artifact any) (*coreresult.Result, error) {
	processName := o.def.Name
	// A gate is "known" if it is registered in the in-process GateRegistry OR
	// declared by the process definition (def.Gates / def.GateBindings). The
	// latter lets the host run an EMPTY GateRegistry and route gate execution
	// out-of-process via the localGateRunner / gateRouter seams (the daemon
	// scheduler neutral path) — the process YAML is the authority on which
	// gate names exist; the registry only holds in-process factory impls.
	if !o.gates.HasGate(processName, gateName) && !o.defDeclaresGate(gateName) {
		return nil, fmt.Errorf("unknown gate %q for process %q", gateName, processName)
	}

	// Cloud-only gates must go through the router — no local fallback.
	if o.gates.IsCloudGate(gateName) {
		return o.RouteGate(ctx, gateName, artifact)
	}

	// Local-only gates run directly without cloud routing.
	if o.localGateRunner != nil {
		if cr, handled, err := o.localGateRunner(ctx, gateName, artifact); handled {
			return cr, err
		}
	}

	// Route through plugin system if a review provider is available.
	if o.gateRouter != nil && o.gateRouter.HasReviewProvider() {
		return o.gateRouter.EvaluateGate(ctx, &GateRouteRequest{
			GateName: gateName,
			Artifact: artifact,
		})
	}

	if artifact != nil {
		lookup, err := o.gates.LookupGate(processName, gateName)
		if err == nil {
			raw, marshalErr := json.Marshal(artifact)
			if marshalErr != nil {
				return nil, fmt.Errorf("marshal gate artifact for %q: %w", gateName, marshalErr)
			}
			return EvaluateGateJSON(ctx, lookup.Factory(), raw)
		}
	}

	// Fallback: direct invocation placeholder. Returns a neutral envelope
	// with Passed=false so callers see a non-error "pending" outcome
	// without having to reason about a missing local pipeline.
	return &coreresult.Result{
		GateName: gateName,
		Passed:   false,
		Reason:   fmt.Sprintf("gate %q execution not yet wired", gateName),
	}, nil
}

// defDeclaresGate reports whether the process definition declares a gate by
// this name, either as a top-level gate config (def.Gates) or as a gate
// binding (def.GateBindings). Used by RunGate so a host running an empty
// in-process GateRegistry can still route def-declared gates out-of-process.
func (o *Orchestrator) defDeclaresGate(gateName string) bool {
	if _, ok := o.def.Gates[gateName]; ok {
		return true
	}
	for _, gb := range o.def.GateBindings {
		if gb.Gate == gateName {
			return true
		}
	}
	return false
}

// RouteGate routes a gate evaluation request through the GateRouter.
// Returns an error if no cloud gate provider is available.
func (o *Orchestrator) RouteGate(ctx context.Context, gateName string, artifact any) (*coreresult.Result, error) {
	if o.gateRouter == nil || !o.gateRouter.HasReviewProvider() {
		return nil, fmt.Errorf("gate %q requires an active review provider", gateName)
	}
	return o.gateRouter.EvaluateGate(ctx, &GateRouteRequest{
		GateName: gateName,
		Artifact: artifact,
	})
}
