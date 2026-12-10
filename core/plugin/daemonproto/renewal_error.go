package daemonproto

import (
	"context"
	"errors"
	"reflect"

	"encoding/json"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/transport"
)

// CodeRenewalTransient is additive. Older consumers reject an unknown code;
// it never changes the meaning of LEASE_LOST or supplies execution authority.
const CodeRenewalTransient = "RENEWAL_TRANSIENT"

type renewalTransientWire struct {
	RunContractVersion int                  `json:"run_contract_version,omitempty"`
	Run                *executor.RunBinding `json:"run_binding,omitempty"`
	ExecutionID        string               `json:"execution_id"`
	TaskID             string               `json:"task_id"`
	Lease              executor.LeaseRef    `json:"lease"`
	Category           string               `json:"category"`
	Phase              string               `json:"phase"`
}

// RenewalTransientError encodes an unconfirmed attempt; nil interfaces and
// typed-nil implementations return INVALID_PARAMS without retry semantics.
func RenewalTransientError(attempt executor.RenewalTransientFacts) *transport.ProtocolError {
	if nilRenewalAttempt(attempt) {
		return Error(CodeInvalidParams, "renewal attempt facts are required")
	}
	binding := attempt.RenewalTransientBinding()
	details := map[string]any{"execution_id": binding.ExecutionID, "task_id": binding.TaskID, "lease": binding.Lease, "category": attempt.RenewalTransientCategory(), "phase": attempt.RenewalTransientPhase()}
	if binding.Run.RunID != "" {
		details["run_binding"] = binding.Run
		if binding.Run.ProviderAdmissionKey != "" {
			details["run_contract_version"] = WorkerBindingContractVersion(binding.Run)
		}
	}
	return &transport.ProtocolError{Code: CodeRenewalTransient, Message: "cannot confirm this renewal attempt", Details: details}
}

// DecodeRenewalError is operation-specific: unavailable progress or terminal
// evidence must never acquire renewal retry semantics. Invalid echoes refuse.
func DecodeRenewalError(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	var wire *transport.ProtocolError
	if !errors.As(err, &wire) || wire == nil || wire.Code != CodeRenewalTransient {
		return DecodeLeaseLossError(ctx, err)
	}
	binding, bound := executor.LeaseBindingFromContext(ctx)
	if !bound || binding.ExecutionID == "" || binding.Lease.Token == "" || binding.Lease.Generation == "" {
		return unusableLoss(binding, err)
	}
	raw, encodeErr := json.Marshal(wire.Details)
	if encodeErr != nil {
		return unusableLoss(binding, err)
	}
	var facts renewalTransientWire
	if DecodeParams(raw, &facts, "renewal_transient") != nil || facts.ExecutionID != binding.ExecutionID || facts.Lease != binding.Lease || !executor.ValidRenewalTransient(facts.Category, facts.Phase) {
		return unusableLoss(binding, err)
	}
	// A rebind attempt precedes durable task correlation, and the opaque wire
	// binding carries no task id. Correlation rests on execution id, exact
	// grant and run; every other phase still requires exact task equality.
	if facts.TaskID != binding.TaskID && (facts.TaskID != "" || facts.Phase != "renewal_rebind") {
		return unusableLoss(binding, err)
	}
	var run executor.RunBinding
	if facts.Run != nil {
		run = *facts.Run
	}
	if !run.Equal(binding.Run) {
		return unusableLoss(binding, err)
	}
	// The received error may retain a provider cause that unwraps to a lease
	// loss; the accepted attempt must not inherit that terminal classification.
	return &executor.RenewalTransientError{Binding: binding, Category: facts.Category, Phase: facts.Phase, Err: wire}
}

func nilRenewalAttempt(attempt executor.RenewalTransientFacts) bool {
	if attempt == nil {
		return true
	}
	value := reflect.ValueOf(attempt)
	switch value.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		return value.IsNil()
	default:
		return false
	}
}
