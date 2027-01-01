package dispatch

import (
	"errors"
	"fmt"
	"strings"

	"wefthq.dev/weft/core/plugin/transport"
)

// providerRefusal is the host's bounded rendering of a provider preflight
// refusal. Every field is from a closed host vocabulary or a bounded safe
// label; provider message text is never retained or rendered.
type providerRefusal struct {
	Step       string
	CauseClass string
	Reason     string
}

// Closed cause classes for a provider that answered the run_contract probe with
// a typed refusal instead of attesting the contract.
var providerRunContractCauseClasses = map[string]bool{
	"auth":        true,
	"network":     true,
	"namespace":   true,
	"state":       true,
	"census":      true,
	"attestation": true,
	"config":      true,
}

// Closed reasons a provider can give for refusing to attest the guarded
// dispatch lifecycle contract. The first nine are a hosted provider's dispatch-enablement
// admission reasons; census_binding_mismatch is the explicit pre-contract
// spelling for a stale service-set census binding.
var providerAttestationRefusalReasons = map[string]bool{
	"provider_not_ready":          true,
	"build_unstamped":             true,
	"census_record_missing":       true,
	"census_record_unreadable":    true,
	"census_record_malformed":     true,
	"census_service_set_stale":    true,
	"census_failed":               true,
	"census_foreign_commit":       true,
	"census_foreign_revision":     true,
	"census_binding_mismatch":     true,
	"census_mismatch":             true,
	"attestation_census_mismatch": true,
}

const dispatchLifecycleNotEnabledPrefix = "dispatch lifecycle not enabled: "

func typedProviderRefusalFromError(err error) *providerRefusal {
	if err == nil {
		return nil
	}
	var pe *transport.ProtocolError
	if !errors.As(err, &pe) || pe == nil {
		return nil
	}
	return decodeProviderRefusal(pe)
}

func decodeProviderRefusal(pe *transport.ProtocolError) *providerRefusal {
	kind := pe.ErrorKind()
	step := detailString(pe.Details, "step")
	class := detailString(pe.Details, "cause_class")
	reason := firstDetailString(pe.Details, "reason", "refusal_reason", "attestation_reason")
	if reason == "" && providerAttestationRefusalReasons[class] {
		reason, class = class, ""
	}
	// That provider's legacy fixed prefix carries the closed admission reason as its only
	// free token. Accept that token only when it is in the closed set; never
	// copy any other provider message text.
	if reason == "" && strings.HasPrefix(pe.Message, dispatchLifecycleNotEnabledPrefix) {
		if candidate := strings.TrimPrefix(pe.Message, dispatchLifecycleNotEnabledPrefix); providerAttestationRefusalReasons[candidate] {
			reason = candidate
		}
	}
	if reason != "" {
		if providerAttestationRefusalReasons[reason] && (step == "" || providerRefusalStepSafe(step)) && (class == "" || providerRunContractCauseClasses[class]) {
			return &providerRefusal{Step: step, CauseClass: class, Reason: reason}
		}
		return nil
	}
	if step == "" || class == "" || !providerRunContractCauseClasses[class] || !providerRefusalStepSafe(step) {
		return nil
	}
	if !providerRefusalKindRecognized(kind) {
		return nil
	}
	return &providerRefusal{Step: step, CauseClass: class}
}

func providerRefusalKindRecognized(kind string) bool {
	switch kind {
	case "", "run_contract_unavailable", "dispatch_lifecycle_unavailable",
		"dispatch_lifecycle_contract_unavailable", "dispatch_lifecycle_attestation_refused",
		"provider_attestation_refused", "attestation_unavailable", "provider_lifecycle_receipts_required":
		return true
	default:
		return false
	}
}

// A step label is a short, fixed, lower-case label such as
// "run_contract dedup namespace". Refusing uppercase, separators used by
// tokens, and boundary whitespace keeps a provider supplied label from
// becoming a channel for arbitrary text.
func providerRefusalStepSafe(step string) bool {
	if step == "" || len(step) > 96 || strings.TrimSpace(step) != step || strings.Contains(step, "  ") {
		return false
	}
	for _, r := range step {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == ' ' || r == '_' || r == '-' || r == '.' {
			continue
		}
		return false
	}
	return true
}

func detailString(details map[string]any, key string) string {
	if details == nil {
		return ""
	}
	value, _ := details[key].(string)
	return value
}

func firstDetailString(details map[string]any, keys ...string) string {
	for _, key := range keys {
		if value := detailString(details, key); value != "" {
			return value
		}
	}
	return ""
}

func (r *providerRefusal) Error(provider, missing string) string {
	method := missing
	if method == "" {
		method = "provider preflight"
	}
	if r.Step != "" {
		method = r.Step
	}
	switch {
	case r.Reason != "" && r.CauseClass != "":
		return fmt.Sprintf("provider %s refused %s at step %q (reason=%q cause_class=%q)", provider, providerRefusalOperation(missing, r.Step), r.Step, r.Reason, r.CauseClass)
	case r.Reason != "":
		if r.Step != "" {
			return fmt.Sprintf("provider %s refused %s at step %q (reason=%q)", provider, providerRefusalOperation(missing, r.Step), r.Step, r.Reason)
		}
		return fmt.Sprintf("provider %s refused %s (reason=%q)", provider, providerRefusalOperation(missing, r.Step), r.Reason)
	default:
		return fmt.Sprintf("provider %s refused %s at step %q (cause_class=%q)", provider, providerRefusalOperation(missing, r.Step), method, r.CauseClass)
	}
}

func providerRefusalOperation(missing, step string) string {
	if missing != "" {
		return missing
	}
	if strings.Contains(step, "run_contract") {
		return "run_contract"
	}
	if strings.Contains(step, "dispatch_lifecycle_contract") {
		return "dispatch_lifecycle_contract"
	}
	return "provider preflight"
}
