package daemonproto

import (
	"encoding/json"
)

// DecodeWorkerLeaseForRequest validates the selected grant and exact request echo.
func DecodeWorkerLeaseForRequest(raw json.RawMessage, params any) (WorkerLeaseResult, error) {
	lease, err := DecodeWorkerLeaseForRecovery(raw)
	request, selected := params.(WorkerLeaseParams)
	if err == nil && lease.LeaseToken != "" && (!selected || lease.ProcessHost != request.ProcessHost || lease.ProcessDrainVersion != request.ProcessDrainVersion) {
		err = Error(CodeInternal, "process recovery lease echo mismatch")
	}
	if err != nil {
		return WorkerLeaseResult{}, err
	}
	if request, ok := params.(WorkerLeaseParams); ok && lease.RunContractVersion > request.RunContractVersion {
		return WorkerLeaseResult{}, Error(CodeInternal, "worker lease exceeds negotiated run contract")
	}
	return lease, nil
}

// CaptureWorkerLeaseSelection retains the acquisition's selected protocol origin.
func CaptureWorkerLeaseSelection(out *WorkerLeaseResult, version int, host ProcessHostIdentity) {
	out.ProcessDrainVersion, out.ProcessHost = version, host
}

// ValidateProcessRecoverySelection checks the original selection for worker recovery codecs.
func ValidateProcessRecoverySelection(raw json.RawMessage) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	var version int
	if json.Unmarshal(fields["process_drain_version"], &version) != nil || version != ProcessDrainRecoveryVersion {
		return ErrorWithKind(CodeInvalidParams, "process recovery selection required", ErrorKindProcessDrainRequired)
	}
	if _, err := DecodeProcessHostIdentity(fields["process_host"]); err != nil {
		return Error(CodeInvalidParams, "invalid process recovery host")
	}
	return nil
}

// Recovery entry points are selected by the serving provider's capability.
// A refusal is never retried through the pre-recovery codec.
func DecodeWorkerLeaseParamsForRecovery(raw json.RawMessage) (WorkerLeaseParams, error) {
	p, err := DecodeWorkerLeaseParams(raw)
	if err == nil {
		err = ValidateProcessRecoverySelection(raw)
	}
	return p, err
}

func DecodeWorkerLeaseForRecovery(raw json.RawMessage) (WorkerLeaseResult, error) {
	p, err := DecodeWorkerLease(raw)
	if err == nil && p.LeaseToken != "" {
		err = ValidateProcessRecoverySelection(raw)
	}
	return p, err
}
