package pluginserver

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"

	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/jsonstrict"
	coreplugin "wefthq.dev/weft/core/plugin"
	wire "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/gatecache"
	"wefthq.dev/weft/plugins/weft-local/internal/gatecatalog"
)

func gatesEvaluateHandler(registry map[string]gate.Gate, land ...landVerification) MethodHandler {
	// This handler is registered directly on the Registry (not via
	// RegisterPluginHandlers), so bridgeHandlerErrors applies the bridge that
	// keeps a *transport.ProtocolError's code + Details intact instead of
	// collapsing to INTERNAL.
	return bridgeHandlerErrors(func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		return evaluateGate(ctx, registry, params, land...)
	})
}

func evaluateGate(ctx context.Context, registry map[string]gate.Gate, params json.RawMessage, land ...landVerification) (json.RawMessage, error) {
	var req gateEvaluateParams
	// The params arrived in a stdio frame and carry evidence decoded later under
	// OpenMaxBytes; decode the envelope under the frame limit it was read under.
	if err := jsonstrict.Decode(params, &req, jsonstrict.WithMaxBytes(transport.DefaultMaxFrameBytes)); err != nil {
		// Malformed params are caller error, not a server fault: surface a typed
		// INVALID_PARAMS so the host doesn't misclassify it as INTERNAL.
		return nil, &transport.ProtocolError{
			Code:    transport.ProtocolCodeInvalid,
			Message: fmt.Sprintf("parse gates.evaluate params: %v", err),
		}
	}

	if len(land) != 0 {
		var evidence map[string]json.RawMessage
		if json.Unmarshal([]byte(req.EvidenceJSON), &evidence) == nil && evidence["landing"] != nil {
			if len(req.LeaseRootContext) != 0 {
				return nil, &transport.ProtocolError{Code: transport.ProtocolCodeInvalid, Message: "landing verification uses coordinator evidence"}
			}
			return land[0].evaluate(ctx, req.GateName, json.RawMessage(req.EvidenceJSON))
		}
	}

	rootContext, err := coreplugin.DecodeLeaseRootContext(req.LeaseRootContext)
	if err != nil {
		return nil, malformedGateEvidence(err)
	}
	if rootContext != nil {
		ctx = coreplugin.WithLeaseRootContext(ctx, rootContext)
	}
	g, ok := registry[req.GateName]
	if !ok {
		// An unknown gate is a caller mistake (wrong/typo'd gate_name), not a
		// server fault. Return a typed INVALID_PARAMS carrying the requested
		// name and the set of registered gates for host-side diagnostics,
		// instead of a generic error that maps to INTERNAL.
		return nil, &transport.ProtocolError{
			Code:    transport.ProtocolCodeInvalid,
			Message: fmt.Sprintf("unknown gate: %s", req.GateName),
			Details: map[string]any{
				"error_kind":      "gate_not_found",
				"gate_name":       req.GateName,
				"available_gates": registeredGateNames(registry),
			},
		}
	}

	if err := validateGateEvidence(req.GateName, []byte(req.EvidenceJSON)); err != nil {
		return nil, malformedGateEvidence(err)
	}
	result, err := g.Check(ctx, gate.StageOutput{
		Stage: req.GateName,
		Data:  json.RawMessage(req.EvidenceJSON),
	})
	if err != nil {
		return nil, err
	}

	violations, err := marshalViolations(result.Violations)
	if err != nil {
		return nil, err
	}
	var annotations []any
	if g.Name() == gatecatalog.Verification || g.Name() == gatecatalog.AcceptanceCheck {
		annotations = result.Annotations
	}
	return json.Marshal(gateEvaluateResponse{
		NotApplicable:        result.NotApplicable,
		EvaluationSkipped:    result.EvaluationSkipped,
		NoChangeValidated:    result.NoChangeValidated,
		Evidence:             result.Evidence,
		ViolationAnnotations: annotations,
		Passed:               result.Passed,
		GateName:             g.Name(),
		GateType:             string(g.Type()),
		Diagnostic:           result.Diagnostic,
		Reason:               result.Reason,
		Violations:           violations,
	})
}

// registeredGateNames returns the sorted set of gate names in the registry,
// used to enrich the unknown-gate protocol error with the valid options.
func registeredGateNames(registry map[string]gate.Gate) []string {
	names := make([]string, 0, len(registry))
	for name := range registry {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// GateRegistry returns the gates p serves over gates.evaluate and
// workflows.transition, rooted at p's project and lease-root allowlist.
func GateRegistry(p *weftlocal.Plugin) map[string]gate.Gate {
	return buildGateRegistry(p.DaemonCapabilities(), gatecache.New(p.RuntimeInputs(), p.DaemonCapabilities().ProjectRoot()), p.RuntimeInputs())
}

func RegisterGateHandlers(r *Registry, p *weftlocal.Plugin) []string {
	registry := GateRegistry(p)
	land := landVerification{plugin: p}
	land.register(r)
	r.Register("gates", wire.MethodLandSettle, func(context.Context, json.RawMessage) (json.RawMessage, error) {
		return nil, &transport.ProtocolError{
			Code:    transport.ProtocolCodeForbidden,
			Message: "landing settlement requires the active storage owner",
			Details: map[string]any{wire.ErrorKindDetailKey: "settlement_storage_owner_required"},
		}
	})
	r.Register("gates", "validate_binding", gatesValidateBindingHandler(registry))
	r.Register("gates", "evaluate", gatesEvaluateHandler(registry, land))
	r.Register("gates", "workspace_root_contract", func(context.Context, json.RawMessage) (json.RawMessage, error) {
		return json.RawMessage(`{"version":1,"supported":true}`), nil
	})
	return []string{"gates"}
}
