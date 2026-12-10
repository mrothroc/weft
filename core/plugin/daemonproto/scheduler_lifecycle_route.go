package daemonproto

import (
	"encoding/json"
)

func IsSchedulerLifecycleMethod(method string) bool {
	switch method {
	case MethodSchedulerDispatchContract, MethodSchedulerDispatchTransfer, MethodSchedulerDispatchReconcile, MethodSchedulerDispatchCancel, MethodSchedulerLifecycleContract, MethodSchedulerLease, MethodSchedulerLifecycleApply, MethodSchedulerAck, MethodSchedulerNack, MethodSchedulerLeaseLost, MethodSchedulerFail, MethodSchedulerExtend:
		return true
	}
	return false
}
func SchedulerRequestAcquisition(request any) (SchedulerAcquisition, bool) {
	switch p := request.(type) {
	case SchedulerLifecycleApplyParams:
		return p.Acquisition, true
	case SchedulerLeaseTokenParams:
		return p.Acquisition, true
	case SchedulerNackParams:
		return p.Acquisition, true
	case SchedulerLeaseLostParams:
		return p.Acquisition, true
	case SchedulerFailParams:
		return p.Acquisition, true
	case SchedulerExtendParams:
		return p.Acquisition, true
	}
	return SchedulerAcquisition{}, false
}

func DecodeSchedulerLifecycleRequest(method string, raw json.RawMessage) (any, error) {
	switch method {
	case MethodSchedulerDispatchContract:
		return DecodeDispatchLifecycleContractParams(raw)
	case MethodSchedulerDispatchTransfer:
		return DecodeSchedulerDispatchTransferParams(raw)
	case MethodSchedulerDispatchReconcile:
		return DecodeSchedulerDispatchReconcileParams(raw)
	case MethodSchedulerDispatchCancel:
		return DecodeSchedulerDispatchCancelParams(raw)
	case MethodSchedulerLifecycleContract:
		return DecodeSchedulerLifecycleContractParams(raw)
	case MethodSchedulerLease:
		return DecodeSchedulerLeaseParams(raw)
	case MethodSchedulerLifecycleApply:
		return DecodeSchedulerLifecycleApplyParams(raw)
	case MethodSchedulerAck:
		return DecodeSchedulerAckParams(raw)
	case MethodSchedulerNack:
		return DecodeSchedulerNackParams(raw)
	case MethodSchedulerLeaseLost:
		return DecodeSchedulerLeaseLostParams(raw)
	case MethodSchedulerFail:
		return DecodeSchedulerFailParams(raw)
	case MethodSchedulerExtend:
		return DecodeSchedulerExtendParams(raw)
	}
	return nil, LifecycleInvalid("scheduler_method")
}
func DecodeSchedulerLifecycleResponse(method string, request any, raw json.RawMessage) (any, error) {
	var out any
	var err error
	matched := false
	switch p := request.(type) {
	case SchedulerDispatchTransferParams:
		if p.Preparation != nil {
			if method != MethodSchedulerDispatchTransfer {
				return nil, LifecycleInvalid("scheduler_method")
			}
			r, e := DecodeSchedulerDispatchTransferResult(raw)
			if e != nil {
				return nil, e
			}
			if r.Preparation == nil || r.Preparation.PreparationID != p.Preparation.PreparationID || r.Preparation.ProviderNamespace != p.Preparation.ExpectedProviderNamespace {
				return nil, LifecycleInvalid("scheduler_preparation_response")
			}
			return r, nil
		}
		var r SchedulerDispatchTransferResult
		r, err = DecodeSchedulerDispatchTransferResult(raw)
		out = r
		matched = method == MethodSchedulerDispatchTransfer && r.Preparation == nil && r.Target.Binding == p.Target.Binding && r.Receipt.Source == p.Source && r.Receipt.Origin == p.Origin && r.Receipt.EffectID == p.EffectID && r.Receipt.CommandDigest == p.CommandDigest
	case SchedulerDispatchReconcileParams:
		if p.Policy != nil {
			if method != MethodSchedulerDispatchReconcile {
				return nil, LifecycleInvalid("scheduler_method")
			}
			r, e := DecodeSchedulerDispatchReconcileResult(raw)
			if e != nil {
				return nil, e
			}
			digest, e := DispatchRequestDigest(p.Policy.Parameters)
			if e != nil || r.Policy == nil || r.Policy.Selection != p.Policy.Selection || r.Policy.Kind != p.Policy.Kind || r.Policy.InputDigest != digest || r.ProviderNamespace != p.ProviderNamespace || r.RepoRoot != p.RepoRoot {
				return nil, LifecycleInvalid("scheduler_policy_response")
			}
			return r, nil
		}
		var r SchedulerDispatchReconcileResult
		r, err = DecodeSchedulerDispatchReconcileResult(raw)
		out = r
		matched = method == MethodSchedulerDispatchReconcile && r.Policy == nil && r.ProviderNamespace == p.ProviderNamespace && r.RepoRoot == p.RepoRoot && len(r.Observations) <= p.Limit
		for _, o := range r.Observations {
			if p.RunID != "" && o.Identity.Run.RunID != p.RunID {
				matched = false
			}
		}
	case SchedulerDispatchCancelParams:
		var r SchedulerDispatchCancelResult
		r, err = DecodeSchedulerDispatchCancelResult(raw)
		out = r
		matched = method == MethodSchedulerDispatchCancel && r.Origin == p.Origin && r.EffectID == p.EffectID && r.CommandDigest == p.CommandDigest

	case DispatchLifecycleContractParams:
		if method == MethodSchedulerDispatchContract {
			out, err = DecodeSchedulerDispatchContractResult(raw)
			matched = true
		} else {
			out, err = DecodeSchedulerLifecycleContractResult(raw)
			matched = method == MethodSchedulerLifecycleContract
		}
	case SchedulerLeaseParams:
		if p.Version == 2 {
			var result SchedulerLeaseResult
			result, err = DecodeSchedulerLeaseResult(raw)
			out = result
			matched = validSchedulerLeaseParams(p) && method == MethodSchedulerLease && result.ReservationID == p.ReservationID && result.RequestDigest == p.RequestDigest && result.ProviderNamespace == p.ProviderNamespace && result.RepoRoot == p.RepoRoot && result.ProducerID == p.ProducerID
		} else {
			out, err = DecodeSchedulerWorkLease(raw)
			matched = method == MethodSchedulerLease
		}
	case SchedulerLifecycleApplyParams:
		var r SchedulerLifecycleApplyResult
		r, err = DecodeSchedulerLifecycleApplyResult(raw)
		out = r
		matched = method == MethodSchedulerLifecycleApply && r.Acquisition == p.Acquisition && r.Receipt.EffectID == p.EffectID && r.Receipt.CommandDigest == p.CommandDigest && r.Receipt.Kind == p.Command.Kind
	case SchedulerFailParams:
		var r SchedulerLifecycleApplyResult
		r, err = DecodeSchedulerLifecycleApplyResult(raw)
		out = r
		matched = method == MethodSchedulerFail && r.Acquisition == p.Acquisition && r.Receipt.EffectID == p.EffectID && r.Receipt.CommandDigest == p.CommandDigest && r.Receipt.Kind == "fail"
	case SchedulerExtendParams:
		var r SchedulerExtendResult
		r, err = DecodeSchedulerExtendResult(raw)
		out = r
		matched = method == MethodSchedulerExtend && r.Acquisition == p.Acquisition
	case SchedulerLeaseTokenParams:
		var r SchedulerAcquisitionAckResult
		r, err = DecodeSchedulerAcquisitionAckResult(raw)
		out = r
		matched = r.Acquisition == p.Acquisition && r.Operation == method
	case SchedulerNackParams:
		var r SchedulerAcquisitionAckResult
		r, err = DecodeSchedulerAcquisitionAckResult(raw)
		out = r
		matched = r.Acquisition == p.Acquisition && r.Operation == method
	case SchedulerLeaseLostParams:
		var r SchedulerAcquisitionAckResult
		r, err = DecodeSchedulerAcquisitionAckResult(raw)
		out = r
		matched = r.Acquisition == p.Acquisition && r.Operation == method
	}
	if err != nil {
		return nil, err
	}
	if !matched {
		return nil, LifecycleInvalid("scheduler_response_binding")
	}
	return out, nil
}
