package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/core/plugin/gatewire"
	"wefthq.dev/weft/core/plugin/transport"
	coreresult "wefthq.dev/weft/core/result"
)

// GateNotFoundError retains the provider's diagnostic while allowing callers to
// distinguish a missing handler from other unavailable evaluations.
type GateNotFoundError struct {
	Gate      string
	Provider  string
	Available []string
	Err       error
}

func (e *GateNotFoundError) Error() string {
	return fmt.Sprintf("gates provider %q cannot evaluate gate %q; available gates: %v: %v", e.Provider, e.Gate, e.Available, e.Err)
}
func (e *GateNotFoundError) Unwrap() error { return e.Err }

// OwnerDeclaresGate reads the active routing owner's declaration. Declaration
// is a routing hint, never evidence that the handler is callable (ADR 0003).
func (r *ComponentRouter) OwnerDeclaresGate(component, name string) bool {
	if r == nil || r.manager == nil {
		return false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	mp := r.findProvider(component)
	if mp == nil || mp.Discovered.Manifest == nil {
		return false
	}
	m := mp.Discovered.Manifest
	if component == "gates" {
		if m.Bundle != nil {
			for _, g := range m.Bundle.Gates {
				if g.Name == name {
					return true
				}
			}
		}
		return false
	}
	names, _ := declaredReviewGateTypes(m.Components.Get(component))
	for _, n := range names {
		if n == name {
			return true
		}
	}
	return false
}

// ComponentRouter exposes the same component routing and declaration reader to
// worker adapters that already hold a ProcessGateRouter.
func (r *ProcessGateRouter) ComponentRouter() *ComponentRouter { return r.router }

// GateEvaluation keeps the original wire result for CLI envelopes as well as
// the validated neutral result used by workers.
type GateEvaluation struct {
	Result *coreresult.Result
	Raw    json.RawMessage
}

// ValidateGateBinding asks the selected catalog owner to validate one
// occurrence. No evaluation credential or lease-root proof is delegated.
func ValidateGateBinding(ctx context.Context, router *ComponentRouter, name string, options json.RawMessage) error {
	return validateGateBinding(ctx, router, name, options, "")
}

// ValidateGatePolicy sends only the selected manifest limit to the project policy owner.
func ValidateGatePolicy(ctx context.Context, router *ComponentRouter, name string, limit time.Duration) error {
	return validateGateBinding(ctx, router, name, nil, limit.String())
}

func validateGateBinding(ctx context.Context, router *ComponentRouter, name string, options json.RawMessage, limit string) error {
	unavailable := errors.New("gates.validate_binding unavailable")
	params, err := json.Marshal(struct {
		Name              string          `json:"gate_name"`
		Options           json.RawMessage `json:"options,omitempty"`
		EvaluationTimeout string          `json:"evaluation_timeout,omitempty"`
	}{name, options, limit})
	if err != nil || strings.TrimSpace(name) == "" {
		return errors.New("invalid gate binding")
	}
	resp, err := router.RouteComponent(ctx, "gates", &Request{Type: TypeRequest, Component: "gates", Method: "validate_binding", Params: params, RequestID: uuid.NewString()})
	if err == nil && resp != nil && resp.Error != nil {
		err = resp.Error
	}
	if err != nil {
		if IsDaemonRestartRequired(err) || errors.Is(err, executor.ErrLeaseLost) {
			return err
		}
		var pe *ProtocolError
		if errors.As(err, &pe) && pe.Code == transport.ProtocolCodeInvalid && pe.Message != "" && len(pe.Message) <= 1024 {
			return errors.New(pe.Message)
		}
		return unavailable
	}
	var reply struct {
		GateName string `json:"gate_name"`
		Valid    bool   `json:"valid"`
	}
	if resp == nil || jsonstrict.Decode(resp.Result, &reply) != nil || reply.GateName != name || !reply.Valid {
		return unavailable
	}
	return nil
}

// EvaluateGatesComponent evaluates catalog evidence through the active gates
// owner. Protocol framing/validation belong here alongside review.evaluate.
func EvaluateGatesComponent(ctx context.Context, router *ComponentRouter, name string, evidence json.RawMessage, reader ...transport.GateCredentialReader) (*coreresult.Result, error) {
	evaluation, err := EvaluateGateComponent(ctx, router, "gates", name, evidence, reader...)
	if err != nil {
		return nil, err
	}
	return evaluation.Result, nil
}

// EvaluateGateComponent shares the direct gate CLI's evidence framing and strict
// result contract with worker catalog dispatch. Review evidence supplies the
// routed request fields; catalog evidence is carried as evidence_json.
func EvaluateGateComponent(ctx context.Context, router *ComponentRouter, component, name string, evidence json.RawMessage, readers ...transport.GateCredentialReader) (*GateEvaluation, error) {
	if component != "gates" && component != "review" {
		return nil, &ProtocolError{Code: "METHOD_NOT_FOUND", Message: "unsupported gate component: " + component}
	}
	if !router.HasComponentProvider(component) {
		return nil, &gate.EvaluationError{Reason: "provider_unavailable", Err: fmt.Errorf("no active %s provider for gate %q", component, name)}
	}
	params, err := GateRequestParams(name, component, evidence)
	if err != nil {
		return nil, err
	}
	if component == "gates" {
		params, err = leaseRootRequestParams(ctx, router, params)
		if err != nil {
			return nil, err
		}
	}
	req := &Request{Type: TypeRequest, Component: component, Method: "evaluate", Params: params, RequestID: uuid.NewString()}
	var reader transport.GateCredentialReader
	if len(readers) != 0 {
		reader = readers[0]
	}
	resp, err := router.routeGate(ctx, name, req, reader)
	if err != nil {
		return nil, normalizeDirectGateError(router, component, name, err, true)
	}
	if resp == nil {
		return nil, badGateResult("provider returned no response")
	}
	if resp.Error != nil {
		return nil, normalizeDirectGateError(router, component, name, resp.Error, false)
	}
	result, err := DecodeGateResult(name, component, resp.Result)
	if err != nil {
		return nil, err
	}
	return &GateEvaluation{Result: result, Raw: resp.Result}, nil
}

func normalizeDirectGateError(router *ComponentRouter, component, name string, err error, sendFailure bool) error {
	var pe *ProtocolError
	if IsDaemonRestartRequired(err) || errors.Is(err, executor.ErrLeaseLost) {
		return err
	}
	if errors.As(err, &pe) && component == "gates" && (pe.Code == "UNKNOWN_GATE" || pe.Details["error_kind"] == "gate_not_found") {
		router.mu.RLock()
		provider := ""
		if mp := router.findProvider(component); mp != nil && mp.Discovered.Manifest != nil {
			provider = mp.Discovered.Manifest.Name
		}
		router.mu.RUnlock()
		var available []string
		raw, _ := json.Marshal(pe.Details["available_gates"])
		_ = json.Unmarshal(raw, &available)
		return &gate.EvaluationError{Reason: "provider_unavailable", Err: &GateNotFoundError{Gate: name, Provider: provider, Available: available, Err: err}}
	}
	if errors.As(err, &pe) && component == "gates" && router.WorkerGateDeclaration(name).EvaluationTimeout > 0 {
		switch {
		case pe.Code == "RESOURCE_EXHAUSTED" && pe.ErrorKind() == transport.GateAdmissionBusy:
			return &gate.EvaluationError{Reason: "provider_busy", Err: pe}
		case pe.Code == transport.ProtocolCodeForbidden && pe.ErrorKind() == transport.GateDrainUnconfirmed:
			return gateDrainRefusal{}
		}
	}
	normalized := NormalizeGateEvaluationError(err)
	if reason := gate.ClassifyEvaluationError(context.Background(), normalized); reason != "" {
		return &gate.EvaluationError{Reason: reason, Err: normalized}
	}
	// A Send failure without a protocol response is a transport failure. Caller
	// cancellation and explicit protocol refusals remain hard errors.
	if sendFailure && !errors.As(err, &pe) && !errors.Is(err, context.Canceled) {
		return &gate.EvaluationError{Reason: "transport_failure", Err: err}
	}
	return normalized
}

// GateRequestParams constructs params for the selected evaluation surface.
func GateRequestParams(name, component string, raw json.RawMessage) (json.RawMessage, error) {
	if component == "review" {
		request, err := gatewire.DecodeDirectRequest(raw, name)
		if err != nil {
			return nil, err
		}
		return json.Marshal(request)
	}
	if _, err := jsonstrict.Object(raw, gateRequestIdentityKeys, jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth), jsonstrict.WithMaxBytes(jsonstrict.OpenMaxBytes)); err != nil {
		return nil, gateJSONError("INVALID_PARAMS", err)
	}
	return json.Marshal(map[string]string{"gate_name": name, "evidence_json": string(raw)})
}

func badGateResult(message string) error {
	return &ProtocolError{Code: "INVALID_RESULT", Message: message}
}
func gateJSONError(code string, err error) error {
	details := map[string]any{"error_kind": "strict_json_upgrade_required"}
	var strict *jsonstrict.Error
	if errors.As(err, &strict) {
		details["rule"] = strict.Rule
	}
	return &ProtocolError{Code: code, Message: err.Error(), Details: details}
}

// DecodeGateResult requires an explicit boolean disposition and a nonempty
// gate name matching the request. Catalog results also require a violations array.
func DecodeGateResult(name, component string, raw json.RawMessage) (*coreresult.Result, error) {
	fields, err := jsonstrict.Object(raw, jsonstrict.KeysOf(reflect.TypeFor[catalogGateResult]()), jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth), jsonstrict.WithMaxBytes(jsonstrict.OpenMaxBytes))
	if err != nil {
		return nil, gateJSONError("INVALID_RESULT", err)
	}

	var passed *bool
	if err := json.Unmarshal(fields["passed"], &passed); err != nil || passed == nil {
		return nil, badGateResult("provider result requires boolean passed")
	}
	var r coreresult.Result
	if component == "gates" {
		var complete catalogGateResult
		if err := jsonstrict.Decode(raw, &complete, jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth), jsonstrict.WithMaxBytes(jsonstrict.OpenMaxBytes)); err != nil {
			return nil, gateJSONError("INVALID_RESULT", err)
		}
		r = complete.Result
	} else if err := jsonstrict.Decode(raw, &r, jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth), jsonstrict.WithMaxBytes(jsonstrict.OpenMaxBytes)); err != nil {
		return nil, gateJSONError("INVALID_RESULT", err)
	}

	if r.GateName != "" && r.GateName != name {
		return nil, badGateResult("provider result gate identity differs from request")
	}
	if component == "gates" && !strings.HasPrefix(strings.TrimSpace(string(fields["violations"])), "[") {
		return nil, badGateResult("gate result requires violations array")
	}
	if r.GateName == "" {
		return nil, badGateResult("gate result requires gate_name")
	}
	if field, ok := fields["not_applicable"]; ok {
		var marker *bool
		if err := json.Unmarshal(field, &marker); err != nil || marker == nil {
			return nil, badGateResult("not_applicable must be a boolean")
		}
	}
	if r.NotApplicable && (!coreresult.ValidNotApplicable(r.Passed, r.Reason, r.Violations) || len(r.ViolationAnnotations) != 0) {
		return nil, badGateResult("not_applicable requires passed=false, a reason, and no violations")
	}
	if field, ok := fields["evaluation_skipped"]; ok {
		var marker *bool
		if err := json.Unmarshal(field, &marker); err != nil || marker == nil {
			return nil, badGateResult("evaluation_skipped must be a boolean")
		}
		if *marker && (!r.Passed || r.NotApplicable) {
			return nil, badGateResult("evaluation_skipped requires an applicable approval")
		}
	}
	if field, ok := fields["no_change_validated"]; ok {
		var marker *bool
		if err := json.Unmarshal(field, &marker); err != nil || marker == nil {
			return nil, badGateResult("no_change_validated must be a boolean")
		}
		if *marker && (!r.Passed || r.NotApplicable || r.EvaluationSkipped) {
			return nil, badGateResult("no_change_validated requires an evaluated pass")
		}
	}
	if field, ok := fields["violation_annotations"]; ok {
		if !strings.HasPrefix(strings.TrimSpace(string(field)), "[") || len(r.ViolationAnnotations) != len(r.Violations) {
			return nil, badGateResult("violation_annotations must be an array aligned with violations")
		}
	}
	if _, ok := fields["diagnostic"]; ok {
		if r.Passed || r.NotApplicable || !coreresult.ValidRejectionDiagnostic(r.Diagnostic) {
			return nil, badGateResult("diagnostic requires a bounded single-line explanation of a rejection")
		}
	}
	if field, ok := fields["evidence"]; ok {
		if !r.Passed || r.NotApplicable || r.EvaluationSkipped ||
			!strings.HasPrefix(strings.TrimSpace(string(field)), "{") {
			return nil, badGateResult("evidence requires an object from an evaluated pass")
		}
	}
	if field, ok := fields["dispute_acknowledgements"]; ok {
		if !strings.HasPrefix(strings.TrimSpace(string(field)), "[") {
			return nil, badGateResult("dispute_acknowledgements must be an array")
		}
		var acks []coreresult.DisputeAcknowledgement
		if err := jsonstrict.Decode(field, &acks, jsonstrict.WithMaxDepth(8), jsonstrict.WithMaxBytes(jsonstrict.OpenMaxBytes)); err != nil {
			return nil, badGateResult("dispute_acknowledgements must contain valid acknowledgement objects")
		}
		if err := coreresult.ValidateDisputeAcknowledgements(acks); err != nil {
			return nil, badGateResult(err.Error())
		}
	}

	return &r, nil
}

// The catalog wire shape extends the neutral result without duplicating it.
type catalogGateResult struct {
	coreresult.Result
	GateType string `json:"gate_type,omitempty"`
}

// Catalog request preflight checks aliases of the shared binding name.
var gateRequestIdentityKeys = func() []string {
	field, ok := reflect.TypeFor[gatewire.Request]().FieldByName("GateName")
	if !ok {
		panic("gate request has no GateName field")
	}
	return jsonstrict.KeysOf(reflect.StructOf([]reflect.StructField{field}))
}()

type gateDrainRefusal struct{}

func (gateDrainRefusal) Error() string { return "gate process drain unconfirmed" }
func (gateDrainRefusal) GateInvocationRefusal() json.RawMessage {
	return json.RawMessage(`{"error_kind":"gate_drain_unconfirmed"}`)
}
