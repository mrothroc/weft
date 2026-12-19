// Package workergates contains the worker-mode glue that adapts plugin
// gate evaluation into the executor.GateRunnerIface used by the daemon
// WorkerLoop.
//
// This package is owned by worker-mode startup. It depends on internal/plugin
// for the process gate router and local-gate runners (plugin discovery is
// independent of this adaptation), and is consumed by internal/cli's
// daemon_worker.go.
//
// Separation of concerns: internal/plugin owns plugin DISCOVERY and the
// generic plugin protocol (PluginManager, ComponentRouter, ProcessGateRouter,
// VerificationGateRunner, ReviewCleanGateRunner). This package owns the
// worker-mode ADAPTATION that wires those plugin-side primitives into the
// daemon worker's gate-runner contract — code that is fundamentally a
// worker concern, not a plugin-system concern.
package workergates

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"reflect"
	"time"

	"wefthq.dev/weft/core/executor"
	coreGate "wefthq.dev/weft/core/gate"
	corePlugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/core/plugin/transport"
	coreresult "wefthq.dev/weft/core/result"
	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/pluginruntime"
	"wefthq.dev/weft/internal/process"
)

// LocalGateRunner runs a gate locally without routing through a plugin provider.
type LocalGateRunner interface {
	RunLocal(ctx context.Context, gateName string, output coreGate.StageOutput) (*coreGate.GateResult, error)
}

// PluginGateRunnerAdapter adapts a plugin.ProcessGateRouter (process.GateRouter)
// to implement core/executor.GateRunnerIface so the daemon WorkerLoop can use
// plugin-provided gate evaluation.
//
// Gates registered as local are executed directly without provider routing.
// All other gates require an active plugin provider and fail hard when one
// is unavailable or crashes.
type PluginGateRunnerAdapter struct {
	router             *plugin.ProcessGateRouter
	localGates         map[string]LocalGateRunner
	localGateProviders map[string]string
}

// NewPluginGateRunnerAdapter wraps a plugin.ProcessGateRouter as a GateRunnerIface.
func NewPluginGateRunnerAdapter(router *plugin.ProcessGateRouter) *PluginGateRunnerAdapter {
	return &PluginGateRunnerAdapter{
		router:             router,
		localGates:         make(map[string]LocalGateRunner),
		localGateProviders: make(map[string]string),
	}
}

// RegisterLocalGate registers a gate that should be executed locally
// instead of routed through the cloud plugin. The serving plugin is unknown.
func (a *PluginGateRunnerAdapter) RegisterLocalGate(name string, runner LocalGateRunner) {
	a.RegisterLocalGateWithProvider(name, "", runner)
}

// RegisterLocalGateWithProvider records the bundled plugin that owns a local
// gate, so an evaluated local gate can name its serving provider. An empty
// provider stays unknown and is reported as "".
func (a *PluginGateRunnerAdapter) RegisterLocalGateWithProvider(name, provider string, runner LocalGateRunner) {
	a.localGates[name] = runner
	if provider == "" {
		delete(a.localGateProviders, name)
		return
	}
	a.localGateProviders[name] = provider
}

// RunGates implements executor.GateRunnerIface by routing each gate through
// the plugin system.
func (a *PluginGateRunnerAdapter) RunGates(ctx context.Context, gateNames []string, output coreGate.StageOutput) (*coreGate.RunResult, error) {
	return a.RunGatesWithCredential(ctx, gateNames, output, nil)
}

// RunGatesWithCredential lends the reader only to routed gate invocations.
func (a *PluginGateRunnerAdapter) RunGatesWithCredential(ctx context.Context, gateNames []string, output coreGate.StageOutput, reader transport.GateCredentialReader) (*coreGate.RunResult, error) {
	validate, err := a.validateWorkerInput(ctx, gateNames, output)
	if err != nil {
		return nil, err
	}
	result := &coreGate.RunResult{
		Accepted: true,
		Results:  make([]coreGate.GateResult, 0, len(gateNames)),
	}

	for _, name := range gateNames {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		start := time.Now()

		selected, inventory := a.selectRoute(name)
		if validate != nil {
			if err := validate(ctx); err != nil {
				return nil, err
			}
		}
		coreworker.RecordGateDisputeRoute(ctx, name, selected)
		if (selected == "local" || selected == "gates") && executor.GateDisputeDispatchFromContext(ctx, name) != nil {
			return nil, &plugin.DaemonBindingsChangedError{Surface: "gate dispute", Reason: "review route changed before adjudication"}
		}
		if selected == "local" {
			localRunner := a.localGates[name]
			slog.Info("gate routed", "gate_name", name, "route", "local")
			gr, err := localRunner.RunLocal(ctx, name, output)
			duration := time.Since(start)
			if err != nil {
				return nil, fmt.Errorf("local gate %q failed: %w", name, err)
			}
			if gr == nil {
				return nil, fmt.Errorf("local gate %q returned nil result", name)
			}
			gr.Provider = a.localGateProviders[name]
			slog.Info("local gate evaluated", "route", "local",
				"gate_name", name,
				"duration_ms", duration.Milliseconds(),
				"passed", gr.Passed,
				"violation_count", len(gr.Violations),
			)
			result.Merge(*gr)
			continue
		}

		var componentRouter *plugin.ComponentRouter
		if a.router != nil {
			componentRouter = a.router.ComponentRouter()
		}
		annotate := func(err error) error {
			class, reason := coreGate.ClassifyUnavailability(ctx, err, &inventory)
			if reason == "" {
				return err
			}
			return &coreGate.EvaluationError{Reason: reason, Class: class, Err: err}
		}
		route := "review.evaluate"
		var cr *coreresult.Result
		var err error
		switch selected {
		case "review":
			routeReq := &process.GateRouteRequest{GateName: name, Artifact: output.Data}
			if dispatch := executor.GateDisputeDispatchFromContext(ctx, name); dispatch != nil {
				routeReq.Disputes = dispatch.Disputes
			}
			cr, err = a.router.EvaluateGateWithCredential(ctx, routeReq, reader)
		case "gates":
			route = "gates.evaluate"
			var evidence json.RawMessage
			evidence, err = catalogEvidence(output.Data)
			if err == nil {
				if validate != nil {
					if err := validate(ctx); err != nil {
						return nil, err
					}
				}
				cr, err = plugin.EvaluateGatesComponent(ctx, componentRouter, name, evidence, reader)
			}
		default:
			slog.Warn("gate route unavailable", "gate_name", name, "route", "unavailable")
			return nil, annotate(ProviderUnavailableError(name))
		}
		slog.Info("gate routed", "gate_name", name, "route", route)

		duration := time.Since(start)

		if err != nil {
			slog.Warn("plugin gate evaluation failed",
				"gate", name,
				"error", err,
				"duration_ms", duration.Milliseconds(),
			)
			if route == "gates.evaluate" {
				return nil, annotate(err)
			}
			return nil, annotate(classifyPluginGateError(name, err))
		}
		if cr == nil {
			return nil, annotate(fmt.Errorf("plugin gate %q returned nil result", name))
		}

		var gr coreGate.GateResult
		var disposition string
		if route == "gates.evaluate" {
			gr, disposition, err = pluginruntime.GateResultFromNeutralResult(name, cr)
		} else {
			gr, disposition, err = gateResultFromCoreResult(name, cr)
		}
		if err != nil {
			return nil, annotate(fmt.Errorf("plugin gate %q result decode: %w", name, err))
		}
		if componentRouter != nil {
			gr.Provider = componentRouter.Binding(selected).Owner
		}

		slog.Info("gate evaluated",
			"gate_name", name,
			"duration_ms", duration.Milliseconds(),
			"disposition", disposition,
			"violation_count", len(gr.Violations),
		)

		result.Merge(gr)
	}

	return result, nil
}

// ProviderUnavailableError reports that a non-local gate has no active provider.
// The worker classifies this error and applies the binding's on_unavailable policy.
func ProviderUnavailableError(gateName string) error {
	return &coreGate.EvaluationError{Reason: "provider_unavailable", Err: fmt.Errorf("no active plugin gate provider for non-local gate %q", gateName)}
}

func gateResultFromCoreResult(name string, cr *coreresult.Result) (coreGate.GateResult, string, error) {
	if id := pluginruntime.ActiveGateDecoderID(); id != "" {
		if decoder := pluginruntime.GateResultDecoderFor(id); decoder != nil {
			return decoder.GateResultFromCoreResult(name, cr)
		}
	}
	return pluginruntime.GateResultFromNeutralResult(name, cr)
}

// String returns a description for logging.
func (a *PluginGateRunnerAdapter) String() string {
	if a.router.HasReviewProvider() || a.router.ComponentRouter().HasComponentProvider("gates") {
		return "plugin-gate-runner (provider)"
	}
	if len(a.localGates) > 0 {
		return "plugin-gate-runner (local-only)"
	}
	return "plugin-gate-runner (no provider)"
}

func classifyPluginGateError(name string, err error) error {
	if corePlugin.IsPluginCrash(err) {
		return fmt.Errorf("plugin crash while evaluating gate %q: %w", name, err)
	}
	return fmt.Errorf("plugin gate %q failed: %w", name, err)
}

// Compile-time check.
var _ interface {
	RunGates(context.Context, []string, coreGate.StageOutput) (*coreGate.RunResult, error)
} = (*PluginGateRunnerAdapter)(nil)

// catalogEvidence uses the producer's wire tags without a parallel field map.
// Other structured evidence remains opaque; unexpected worker payloads are bugs.
func catalogEvidence(data any) (json.RawMessage, error) {
	switch v := data.(type) {
	case coreworker.WorkflowGateInput:
		return json.Marshal(v)
	case *coreworker.WorkflowGateInput:
		if v != nil {
			return json.Marshal(v)
		}
	case json.RawMessage:
		return v, nil
	case []byte:
		return json.RawMessage(v), nil
	default:
		if data != nil && reflect.TypeOf(data).Kind() == reflect.Map {
			return json.Marshal(data)
		}
	}
	return nil, fmt.Errorf("unsupported worker gate evidence %T", data)
}

// selectRoute is shared by execution and prompt declaration observation.
func (a *PluginGateRunnerAdapter) selectRoute(name string) (string, coreGate.EvaluationInventory) {
	if _, ok := a.localGates[name]; ok {
		return "local", coreGate.EvaluationInventory{}
	}
	if a.router == nil {
		return "", coreGate.EvaluationInventory{}
	}
	r := a.router.ComponentRouter()
	inventory := coreGate.EvaluationInventory{GatesOwnerDeclares: r.OwnerDeclaresGate("gates", name), ReviewOwnerDeclares: r.OwnerDeclaresGate("review", name), HasReviewProvider: a.router.HasReviewProvider()}
	switch {
	case inventory.ReviewOwnerDeclares:
		return "review", inventory
	case inventory.GatesOwnerDeclares:
		return "gates", inventory
	case inventory.HasReviewProvider:
		return "review", inventory
	default:
		return "", inventory
	}
}

func (a *PluginGateRunnerAdapter) ObserveGatePromptCapabilities(ctx context.Context, names []string) (map[string][]string, func(context.Context) error, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	out := make(map[string][]string, len(names))
	routes := make(map[string]string, len(names))
	captured := map[string]plugin.ComponentBinding{}
	locals := map[string]LocalGateRunner{}
	validators := []func(context.Context) error{}
	for _, name := range names {
		selected, _ := a.selectRoute(name)
		routes[name] = selected
		if selected == "local" {
			locals[name] = a.localGates[name]
			if observer, ok := a.localGates[name].(coreworker.GatePromptCapabilityObserver); ok {
				caps, validate, err := observer.ObserveGatePromptCapabilities(ctx, []string{name})
				if err != nil {
					return nil, nil, err
				}
				if len(caps[name]) > 0 && validate == nil {
					return nil, nil, fmt.Errorf("local prompt capabilities require a validator")
				}
				out[name] = append([]string(nil), caps[name]...)
				if validate != nil {
					validators = append(validators, validate)
				}
			}
			continue
		}
		if selected == "" {
			continue
		}
		router := a.router.ComponentRouter()
		if err := router.ValidateBindings("gate prompt capabilities"); err != nil {
			return nil, nil, err
		}
		binding := router.Binding(selected)
		if err := binding.Validate(); err != nil {
			return nil, nil, err
		}
		captured[selected] = binding
		for _, capability := range binding.Capabilities {
			out[name] = append(out[name], capability.Name)
		}
	}
	validate := func(ctx context.Context) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		for name, old := range routes {
			next, _ := a.selectRoute(name)
			if old != next {
				return &plugin.DaemonBindingsChangedError{Surface: "gate prompt capabilities", Reason: "selected validator changed"}
			}
		}
		for name, old := range locals {
			if !reflect.DeepEqual(old, a.localGates[name]) {
				return &plugin.DaemonBindingsChangedError{Surface: "gate prompt capabilities", Reason: "local validator changed"}
			}
		}
		for component, old := range captured {
			router := a.router.ComponentRouter()
			if err := router.ValidateBindings("gate prompt capabilities"); err != nil {
				return err
			}
			next := router.Binding(component)
			if !old.Same(next) {
				return &plugin.DaemonBindingsChangedError{Surface: "gate prompt capabilities", OldOwner: old.Owner, NewOwner: next.Owner, Reason: old.ChangeReason(next)}
			}
			if err := next.Validate(); err != nil {
				return err
			}
		}
		for _, check := range validators {
			if err := check(ctx); err != nil {
				return err
			}
		}
		return nil
	}
	return out, validate, nil
}
