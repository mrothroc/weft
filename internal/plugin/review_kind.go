package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/gatewire"
)

const reviewKindConfigKey = "review_kind_by_type"

// reviewKindRules snapshots the selected owner's declaration. An empty value
// means the selector serves a non-review evaluator.
func reviewKindRules(component *Component) (map[string]string, error) {
	raw, present := component.Config[reviewKindConfigKey]
	if !present {
		return nil, nil
	}
	data, err := json.Marshal(raw)
	if err != nil {
		return nil, fmt.Errorf("%s must be an object", reviewKindConfigKey)
	}
	var entries map[string][]string
	if err := json.Unmarshal(data, &entries); err != nil || entries == nil {
		return nil, fmt.Errorf("%s must be an object of kind lists", reviewKindConfigKey)
	}
	rules := make(map[string]string, len(entries))
	for selector, kinds := range entries {
		if selector == "" || strings.TrimSpace(selector) != selector || kinds == nil || len(kinds) > 1 {
			return nil, fmt.Errorf("%s entry %q must name a selector and contain zero or one kind", reviewKindConfigKey, selector)
		}
		rules[selector] = ""
		if len(kinds) == 1 {
			kind := kinds[0]
			if kind == "" || strings.TrimSpace(kind) != kind {
				return nil, fmt.Errorf("%s entry %q must contain a nonblank kind without surrounding whitespace", reviewKindConfigKey, selector)
			}
			rules[selector] = kind
		}
	}
	return rules, nil
}

func (b ComponentBinding) reviewKind(name, selector string) (string, error) {
	if b.declarationError != "" {
		return "", reviewKindError(fmt.Sprintf("review provider %q declaration unavailable: %s", b.Owner, b.declarationError))
	}
	if b.reviewKindsError != nil {
		return "", reviewKindError(fmt.Sprintf("review provider %q: %v", b.Owner, b.reviewKindsError))
	}
	kind, declared := b.reviewKinds[selector]
	if !declared {
		return "", reviewKindError(fmt.Sprintf("review provider %q must classify selector %q in %s", b.Owner, selector, reviewKindConfigKey))
	}
	if namedKind, declared := b.reviewKinds[name]; declared && namedKind != kind {
		return "", reviewKindError(fmt.Sprintf("review provider %q assigns conflicting kinds to gate %q and selector %q", b.Owner, name, selector))
	}
	return kind, nil
}

func reviewKindError(message string) error {
	return &ProtocolError{Code: "INVALID_PARAMS", Message: message, Details: map[string]any{"error_kind": "malformed_evidence"}}
}

func (r *ComponentRouter) reviewEvaluationBinding() (ComponentBinding, error) {
	if err := r.ValidateBindings("review"); err != nil {
		return ComponentBinding{}, err
	}
	binding := r.Binding("review")
	if !binding.active {
		return ComponentBinding{}, noActiveComponentProvider("review")
	}
	return binding, nil
}

func (r *ComponentRouter) routeReviewEvaluation(ctx context.Context, req *Request, gate *gateInvocation, binding ComponentBinding) (*Response, error) {
	decoded, err := gatewire.DecodeRequest(req.Params)
	if err != nil {
		return nil, err
	}
	if gate != nil && decoded.GateName != gate.name {
		return nil, reviewKindError("request gate identity does not match the routed gate")
	}
	want, err := binding.reviewKind(decoded.GateName, decoded.Type)
	if err != nil {
		return nil, err
	}
	if decoded.ReviewKind != want {
		if want == "" {
			return nil, reviewKindError(fmt.Sprintf("omit review_kind for selector %q", decoded.Type))
		}
		return nil, reviewKindError(fmt.Sprintf("selector %q requires review_kind %q", decoded.Type, want))
	}
	validate := func() error {
		if err := r.ValidateBindings("review"); err != nil {
			return err
		}
		if _, err := r.manager.admitBinding(binding); err != nil {
			if guardErr := r.ValidateBindings("review"); guardErr != nil {
				return guardErr
			}
			return &ProtocolError{Code: "FORBIDDEN", Message: "review gate provider binding changed"}
		}
		return nil
	}
	if err := validate(); err != nil {
		return nil, err
	}
	if gate != nil {
		if dispute := executor.GateDisputeDispatchFromContext(ctx, gate.name); dispute != nil {
			dispute.ProviderID = binding.Owner
		}
	}
	return r.sendBoundInvocation(ctx, "review", req, gate, binding.transport, binding.servingIdentity, binding.delegatedGateMethods, validate)
}
