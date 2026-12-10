package pluginserver

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"

	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/jsonstrict"
	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/process"
	"wefthq.dev/weft/core/transition"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/workflows"
)

func workflowsListHandler(_ context.Context, _ json.RawMessage) (json.RawMessage, error) {
	bundled, err := workflows.Bundled()
	if err != nil {
		return nil, err
	}

	names := make([]string, 0, len(bundled))
	for name := range bundled {
		names = append(names, name)
	}
	sort.Strings(names)

	return json.Marshal(struct {
		Workflows []string `json:"workflows"`
	}{
		Workflows: names,
	})
}

func workflowsLoadHandler(_ context.Context, params json.RawMessage) (json.RawMessage, error) {
	var req struct {
		Name string `json:"name"`
	}
	if err := jsonstrict.Decode(params, &req); err != nil {
		return nil, fmt.Errorf("parse workflows.load params: %w", err)
	}

	data, err := workflows.Read(req.Name)
	if err != nil {
		return nil, err
	}

	return json.Marshal(struct {
		Name string `json:"name"`
		YAML string `json:"yaml"`
	}{
		Name: req.Name,
		YAML: string(data),
	})
}

func workflowsTransitionHandler(registry map[string]gate.Gate) MethodHandler {
	// Like gates.evaluate, this handler is registered directly on the Registry.
	// Wrap it so a structured gate error (e.g. MALFORMED_EVIDENCE or
	// GATE_BLOCKED) keeps its wire code instead of collapsing to INTERNAL.
	return bridgeHandlerErrors(func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		return runWorkflowTransition(ctx, registry, params)
	})
}

func runWorkflowTransition(ctx context.Context, registry map[string]gate.Gate, params json.RawMessage) (json.RawMessage, error) {
	var req struct {
		WorkflowName     string          `json:"workflow_name"`
		WorkflowYAML     string          `json:"workflow_yaml"`
		From             string          `json:"from"`
		To               string          `json:"to"`
		EvidenceJSON     string          `json:"evidence_json"`
		LeaseRootContext json.RawMessage `json:"lease_root_context,omitempty"`
	}
	// Same as gates.evaluate: the frame limit bounds params that carry evidence.
	if err := jsonstrict.Decode(params, &req, jsonstrict.WithMaxBytes(transport.DefaultMaxFrameBytes)); err != nil {
		return nil, fmt.Errorf("parse workflows.transition params: %w", err)
	}

	rootContext, err := coreplugin.DecodeLeaseRootContext(req.LeaseRootContext)
	if err != nil {
		return nil, malformedGateEvidence(err)
	}
	if rootContext != nil {
		ctx = coreplugin.WithLeaseRootContext(ctx, rootContext)
	}
	workflowYAML := []byte(req.WorkflowYAML)
	if len(workflowYAML) == 0 {
		data, err := workflows.Read(req.WorkflowName)
		if err != nil {
			return nil, err
		}
		workflowYAML = data
	}

	def, err := process.ParseProcessYAML(workflowYAML)
	if err != nil {
		return nil, err
	}

	gatesMap := make(map[string]transition.GateFunc, len(registry))
	for name, gateImpl := range registry {
		gatesMap[name] = gateImpl.Check
	}

	result, err := transition.Run(ctx, def, req.From, req.To, gate.StageOutput{
		Stage: req.WorkflowName,
		Data:  json.RawMessage(req.EvidenceJSON),
	}, gatesMap)
	if err != nil {
		return nil, err
	}

	violations, err := marshalViolations(result.Violations)
	if err != nil {
		return nil, err
	}
	return json.Marshal(struct {
		Passed             bool            `json:"passed"`
		NotApplicableGates []string        `json:"not_applicable_gates,omitempty"`
		Violations         json.RawMessage `json:"violations"`
	}{
		Passed:             result.Accepted,
		NotApplicableGates: result.NotApplicableGateNames(),
		Violations:         violations,
	})
}

func RegisterWorkflowHandlers(r *Registry, p *weftlocal.Plugin) []string {
	registry := GateRegistry(p)
	r.Register("workflows", "list", workflowsListHandler)
	r.Register("workflows", "load", workflowsLoadHandler)
	r.Register("workflows", "transition", workflowsTransitionHandler(registry))
	return []string{"workflows"}
}
