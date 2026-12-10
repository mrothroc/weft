package daemonproto

import "encoding/json"

func DecodeDispatchSettlementCommand(raw json.RawMessage) (DispatchSettlementCommand, error) {
	return DecodeLifecycle[DispatchSettlementCommand](raw, ValidateDispatchSettlement)
}
func DecodeDispatchSettlementContractResult(raw json.RawMessage) (DispatchSettlementContractResult, error) {
	return DecodeLifecycle[DispatchSettlementContractResult](raw, ValidateDispatchSettlement)
}
func DecodeDispatchSettlementPendingParams(raw json.RawMessage) (DispatchSettlementPendingParams, error) {
	return DecodeLifecycle[DispatchSettlementPendingParams](raw, ValidateDispatchSettlement)
}
func DecodeDispatchSettlementPendingResult(raw json.RawMessage) (DispatchSettlementPendingResult, error) {
	return DecodeLifecycle[DispatchSettlementPendingResult](raw, ValidateDispatchSettlement)
}
func DecodeDispatchSettlementReadResult(raw json.RawMessage) (DispatchSettlementReadResult, error) {
	return DecodeLifecycle[DispatchSettlementReadResult](raw, ValidateDispatchSettlement)
}
func DecodeDispatchSettlementApplyParams(raw json.RawMessage) (DispatchSettlementApplyParams, error) {
	return DecodeLifecycle[DispatchSettlementApplyParams](raw, ValidateDispatchSettlement)
}
func DecodeDispatchSettlementApplyResult(raw json.RawMessage) (DispatchSettlementApplyResult, error) {
	return DecodeLifecycle[DispatchSettlementApplyResult](raw, ValidateDispatchSettlement)
}
func DecodeDispatchSettlementReceipt(raw json.RawMessage) (DispatchSettlementReceipt, error) {
	return DecodeLifecycle[DispatchSettlementReceipt](raw, ValidateDispatchSettlement)
}

func DecodeDispatchSettlementRequest(method string, raw json.RawMessage) (any, error) {
	switch method {
	case MethodDispatchSettlementContract:
		return DecodeDispatchLifecycleContractParams(raw)
	case MethodDispatchSettlementRead:
		return DecodeDispatchLifecycleReadParams(raw)
	case MethodEscalationListPending:
		return DecodeDispatchSettlementPendingParams(raw)
	case MethodDispatchSettlementApply:
		return DecodeDispatchSettlementApplyParams(raw)
	default:
		return nil, LifecycleInvalid("settlement_method")
	}
}

func DecodeDispatchSettlementResponse(request any, raw json.RawMessage) (any, error) {
	var result any
	var err error
	matched := false
	switch p := request.(type) {
	case DispatchLifecycleContractParams:
		result, err = DecodeDispatchSettlementContractResult(raw)
		matched = true
	case DispatchLifecycleReadParams:
		var r DispatchSettlementReadResult
		r, err = DecodeDispatchSettlementReadResult(raw)
		result = r
		matched = r.Lifecycle.Binding == p.Binding && r.Lifecycle.Handle == p.Handle && r.Lifecycle.ProviderNamespace == p.ExpectedProviderNamespace
	case DispatchSettlementPendingParams:
		var r DispatchSettlementPendingResult
		r, err = DecodeDispatchSettlementPendingResult(raw)
		result = r
		matched = r.RepoRoot == p.RepoRoot && r.TaskID == p.TaskID && r.ProviderNamespace == p.ExpectedProviderNamespace
	case DispatchSettlementApplyParams:
		var r DispatchSettlementApplyResult
		r, err = DecodeDispatchSettlementApplyResult(raw)
		result = r
		matched = r.Binding == p.Binding && r.Handle == p.Handle && r.ProviderNamespace == p.ExpectedProviderNamespace &&
			r.Receipt.EffectID == p.EffectID && r.Receipt.CommandDigest == p.CommandDigest && r.Receipt.Command == p.Command
	}
	if err != nil {
		return nil, err
	}
	if !matched {
		return nil, LifecycleInvalid("settlement_response_binding")
	}
	return result, nil
}
