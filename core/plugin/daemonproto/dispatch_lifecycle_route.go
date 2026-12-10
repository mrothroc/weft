package daemonproto

import "encoding/json"

// DecodeDispatchLifecycleRequest validates originals before provider resolution.
func DecodeDispatchLifecycleRequest(method string, raw json.RawMessage) (any, error) {
	switch method {
	case MethodDispatchLifecycleContract:
		return DecodeDispatchLifecycleContractParams(raw)
	case MethodDispatchLifecycleOpen:
		return DecodeDispatchLifecycleOpenParams(raw)
	case MethodDispatchLifecycleRead:
		return DecodeDispatchLifecycleReadParams(raw)
	case MethodDispatchLifecycleApply:
		return DecodeDispatchLifecycleApplyParams(raw)
	case MethodWorkSessionReserve:
		return DecodeWorkSessionReserveParams(raw)
	case MethodWorkSessionRelease:
		return DecodeWorkSessionReleaseParams(raw)
	default:
		return nil, LifecycleInvalid("method")
	}
}

// DecodeDispatchLifecycleResponse performs the complete operation decoder and
// compares original request identities before a caller may consume the result.
func DecodeDispatchLifecycleResponse(request any, raw json.RawMessage) (any, error) {
	var result any
	var err error
	matched := false
	switch p := request.(type) {
	case DispatchLifecycleContractParams:
		result, err = DecodeDispatchLifecycleContractResult(raw)
		matched = true
	case DispatchLifecycleOpenParams:
		var r DispatchLifecycleOpenResult
		r, err = DecodeDispatchLifecycleOpenResult(raw)
		result = r
		matched = r.Binding == p.Binding && r.ProviderNamespace == p.ExpectedProviderNamespace && r.Handle.Generation == p.Generation && r.Handle.ClaimID == p.ClaimID
	case DispatchLifecycleReadParams:
		var r DispatchLifecycleReadResult
		r, err = DecodeDispatchLifecycleReadResult(raw)
		result = r
		matched = r.Binding == p.Binding && r.ProviderNamespace == p.ExpectedProviderNamespace && r.Handle == p.Handle
	case DispatchLifecycleApplyParams:
		var r DispatchLifecycleApplyResult
		r, err = DecodeDispatchLifecycleApplyResult(raw)
		result = r
		matched = r.Binding == p.Binding && r.ProviderNamespace == p.ExpectedProviderNamespace && r.Handle == p.Handle && r.Receipt.EffectID == p.EffectID && r.Receipt.CommandDigest == p.CommandDigest && r.Receipt.Kind == p.Command.Kind
	case WorkSessionReserveParams:
		var r WorkSessionReserveResult
		r, err = DecodeWorkSessionReserveResult(raw)
		result = r
		matched = r.PreparationID == p.PreparationID && r.ProviderNamespace == p.ExpectedProviderNamespace
	case WorkSessionReleaseParams:
		var r WorkSessionReleaseResult
		r, err = DecodeWorkSessionReleaseResult(raw)
		result = r
		matched = r.PreparationID == p.PreparationID && r.SessionID == p.SessionID && r.ProviderNamespace == p.ExpectedProviderNamespace
	}
	if err != nil {
		return nil, err
	}
	if !matched {
		return nil, LifecycleInvalid("response_binding")
	}
	return result, nil
}
