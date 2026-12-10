package daemonproto

import (
	"encoding/json"
	"wefthq.dev/weft/core/executor"
	public "wefthq.dev/weft/core/plugin/daemonproto"
)

func DecodeWorkerResolveRunBindingParamsForRecovery(raw json.RawMessage) (WorkerResolveRunBindingParams, error) {
	p, err := DecodeWorkerResolveRunBindingParams(raw)
	if err == nil {
		err = public.ValidateProcessRecoverySelection(raw)
	}
	return p, err
}

func DecodeWorkerResolveRunBindingResultForRecovery(raw json.RawMessage, ref executor.LeaseRef) (WorkerResolveRunBindingResult, error) {
	p, err := DecodeWorkerResolveRunBindingResult(raw, ref)
	if err == nil {
		err = public.ValidateProcessRecoverySelection(raw)
	}
	return p, err
}

func DecodeWorkerListResultForRecovery(raw json.RawMessage) (WorkerListResult, error) {
	return decodeWorkerListResult(raw, true, true)
}
