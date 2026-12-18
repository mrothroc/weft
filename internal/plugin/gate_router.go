package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/core/plugin/gatewire"
	"wefthq.dev/weft/core/plugin/transport"
	coreresult "wefthq.dev/weft/core/result"
	"wefthq.dev/weft/internal/process"
)

// ProcessGateRouter implements process.GateRouter by routing gate evaluation
// requests through the active plugin component. The router owns the route
// envelope; the selected plugin owns the input schema and the rich result
// payload carried in core/result.Result.Details.
type ProcessGateRouter struct {
	router *ComponentRouter
}

var _ process.GateRouter = (*ProcessGateRouter)(nil)

// NewProcessGateRouter creates a ProcessGateRouter backed by a ComponentRouter.
func NewProcessGateRouter(router *ComponentRouter) *ProcessGateRouter {
	return &ProcessGateRouter{router: router}
}

// HasReviewProvider reports whether an active plugin can evaluate routed gates.
func (r *ProcessGateRouter) HasReviewProvider() bool {
	return r.router.HasReviewProvider()
}

// EvaluateGate forwards an opaque artifact to the active plugin and decodes
// the neutral result envelope.
func (r *ProcessGateRouter) EvaluateGate(ctx context.Context, req *process.GateRouteRequest) (*coreresult.Result, error) {
	return r.EvaluateGateWithCredential(ctx, req, nil)
}

// EvaluateGateWithCredential evaluates using the worker gate invocation reader.
func (r *ProcessGateRouter) EvaluateGateWithCredential(ctx context.Context, req *process.GateRouteRequest, reader transport.GateCredentialReader) (*coreresult.Result, error) {
	reviewType := strings.TrimSpace(req.ReviewType)
	if reviewType == "" {
		reviewType = req.GateName
	}
	root := strings.TrimSpace(req.Root)
	if route, ok := ReviewRouteFromContext(ctx); ok {
		if typ := strings.TrimSpace(route.Type); typ != "" {
			reviewType = typ
		}
		if routeRoot := strings.TrimSpace(route.Root); routeRoot != "" {
			root = routeRoot
		}
	}
	binding, err := r.router.reviewEvaluationBinding()
	if err != nil {
		return nil, fmt.Errorf("routing gate %q: %w", req.GateName, NormalizeGateEvaluationError(err))
	}
	reviewKind, err := binding.reviewKind(req.GateName, reviewType)
	if err != nil {
		return nil, err
	}
	payload, err := marshalGateInput(req.Artifact)
	if err != nil {
		return nil, fmt.Errorf("marshaling gate input: %w", err)
	}
	if len(payload) == 0 {
		payload = nil // A request without evidence carries an explicit JSON null.
	}
	envelope := gatewire.Request{
		GateName:   req.GateName,
		Type:       reviewType,
		ReviewKind: reviewKind,
		Root:       root,
		Payload:    payload,
		Focus:      ReviewFocusFromContext(ctx),
	}
	dispute := executor.GateDisputeDispatchFromContext(ctx, req.GateName)
	if len(req.Disputes) != 0 {
		envelope.Disputes = req.Disputes
		if dispute != nil {
			dispute.Disputes = append([]executor.GateDispute(nil), req.Disputes...)
		}
	} else if dispute != nil {
		envelope.Disputes = dispute.Disputes
	}
	params, err := json.Marshal(envelope)
	if err != nil {
		return nil, fmt.Errorf("marshaling gate request: %w", err)
	}

	pluginReq := &Request{
		Type:      TypeRequest,
		Component: "review",
		Method:    "evaluate",
		Params:    params,
		RequestID: uuid.NewString(),
	}

	invocation := &gateInvocation{name: req.GateName, reader: reader}
	resp, err := r.router.routeReviewEvaluation(ctx, pluginReq, invocation, binding)
	if dispute != nil {
		dispute.Responded = resp != nil
	}
	if err != nil {
		return nil, fmt.Errorf("routing gate %q: %w", req.GateName, NormalizeGateEvaluationError(err))
	}
	if resp == nil {
		return nil, fmt.Errorf("gate %q returned no response", req.GateName)
	}
	if resp.Error != nil {
		return nil, fmt.Errorf("gate %q error: %w", req.GateName, NormalizeGateEvaluationError(resp.Error))
	}

	if len(resp.Result) == 0 {
		return nil, fmt.Errorf("gate %q returned an empty result", req.GateName)
	}
	if _, err := jsonstrict.Object(resp.Result, gateResponseKeys(reflect.TypeFor[coreresult.Result]()), jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth), jsonstrict.WithMaxBytes(jsonstrict.OpenMaxBytes)); err != nil {
		return nil, gateJSONError("INVALID_RESULT", err)
	}
	var result coreresult.Result
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		return nil, fmt.Errorf("decoding gate %q result: %w", req.GateName, err)
	}
	// Surface the specific upgrade error for the retired response shape
	// before validating the canonical envelope.
	if isPreEnvelopeCloudResponse(&result, resp.Result) {
		return nil, &ProtocolError{Code: "INVALID_RESULT", Message: fmt.Sprintf("gate %q: the review provider response is missing the required coreresult envelope. The handler is behind the expected version (upgrade the active review provider for strict-json-v1)", req.GateName), Details: map[string]any{"error_kind": "strict_json_upgrade_required", "rule": "legacy_envelope"}}
	}

	return DecodeGateResult(req.GateName, "review", resp.Result)
}

// isPreEnvelopeCloudResponse reports whether the raw response bytes look
// like the pre-envelope cloud wire shape (top-level disposition / findings /
// source_sha) rather than the canonical coreresult.Result envelope.
//
// Triggers when:
//   - the decoded coreresult.Result has neither Details nor any Violations
//     (so the envelope appears empty), AND
//   - the raw bytes parse as a JSON object containing at least one rich
//     gate.Result top-level key.
//
// The "envelope-looks-empty" guard prevents false positives on legitimate
// minimal envelopes (Passed=true / Reason="ok" / no findings). A new cloud
// emitting the envelope will always populate Details (the rich DTO), so
// Details emptiness is a reliable discriminator for "this came from a
// pre-envelope producer".
//
// The retired Details-promotion shim used the same probe but copied
// bytes into Details. After paired host + cloud plugin deploys this
// branch should never fire in production; it exists to surface
// operator-visible failure when the deploy ordering is wrong instead of
// a silent verdict flip at the next layer up.
func isPreEnvelopeCloudResponse(decoded *coreresult.Result, raw []byte) bool {
	if decoded == nil {
		return false
	}
	// Legitimate envelope: either Details carries the rich DTO (modern
	// cloud) or Violations carries actionable items (any envelope-aware
	// producer). If either is populated, this is not pre-envelope.
	if len(decoded.Details) > 0 || len(decoded.Violations) > 0 {
		return false
	}
	// Empty envelope might still be legitimate (Passed=true with no
	// findings). Only treat as pre-envelope when the raw bytes carry
	// rich top-level keys that the envelope contract forbids at root.
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(raw, &probe); err != nil {
		return false
	}
	for _, key := range preEnvelopeCloudKeys {
		if _, ok := probe[key]; ok {
			return true
		}
	}
	return false
}

func marshalGateInput(artifact any) (json.RawMessage, error) {
	switch v := artifact.(type) {
	case nil:
		return nil, nil
	case json.RawMessage:
		return v, nil
	case []byte:
		return json.RawMessage(v), nil
	default:
		data, err := json.Marshal(v)
		if err != nil {
			return nil, err
		}
		return json.RawMessage(data), nil
	}
}

// gateResponseKeys supplies the original-byte envelope classifier.
func gateResponseKeys(t reflect.Type) []string {
	return append(jsonstrict.KeysOf(t), preEnvelopeCloudKeys...)
}

// Retired pre-envelope discriminators classify a refusal, not an accepted DTO.
var preEnvelopeCloudKeys = []string{"disposition", "findings", "source_sha"}
