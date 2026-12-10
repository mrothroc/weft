package daemonproto

import (
	"encoding/json"
	"errors"
	"fmt"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/transport"
)

type schedulerFencingDetails struct {
	ErrorKind         string `json:"error_kind"`
	ProviderNamespace string `json:"provider_namespace"`
	TaskID            string `json:"task_id"`
	AcquisitionID     string `json:"acquisition_id"`
	Generation        string `json:"generation"`
	Reason            string `json:"reason"`
}
type SchedulerAcquisitionFencedError struct{ TaskID, AcquisitionID, Generation, Reason string }

func (e *SchedulerAcquisitionFencedError) Error() string {
	return fmt.Sprintf("scheduler acquisition fenced: %s (task %s, acquisition %s)", e.Reason, e.TaskID, e.AcquisitionID)
}
func EncodeSchedulerAcquisitionFencingError(a SchedulerAcquisition, reason string) error {
	raw, _ := json.Marshal(schedulerFencingDetails{ErrorKindLifecycleFenced, a.ProviderNamespace, a.TaskID, a.AcquisitionID, a.Lease.Generation, reason})
	var details map[string]any
	if json.Unmarshal(raw, &details) != nil {
		return Error(transport.ProtocolCodeInternalFallback, "scheduler authority unavailable")
	}
	return &transport.ProtocolError{Code: transport.ProtocolCodeConflict, Message: "scheduler acquisition refused", Details: details}
}
func DecodeSchedulerAcquisitionFencingError(cause error, a SchedulerAcquisition) error {
	var pe *transport.ProtocolError
	if !errors.As(cause, &pe) || !pe.HasValidatedErrorEvidence() || pe.Code != transport.ProtocolCodeConflict {
		return cause
	}
	raw, err := json.Marshal(pe.Details)
	if err != nil {
		return cause
	}
	p, err := DecodeLifecycle[schedulerFencingDetails](raw, schedulerLifecycleValid)
	if err != nil || p.ErrorKind != ErrorKindLifecycleFenced || p.ProviderNamespace != a.ProviderNamespace || p.TaskID != a.TaskID || p.AcquisitionID != a.AcquisitionID || p.Generation != a.Lease.Generation {
		return cause
	}
	switch p.Reason {
	case "replaced", "expired", "revoked", "settled", "unknown":
	default:
		return cause
	}
	typed := &SchedulerAcquisitionFencedError{a.TaskID, a.AcquisitionID, a.Lease.Generation, p.Reason}
	return errors.Join(typed, &executor.LeaseLostError{Loss: executor.LeaseLoss{ExecutionID: a.AcquisitionID, TaskID: a.TaskID, Lease: executor.LeaseRef{Token: a.Lease.Token, Generation: a.Lease.Generation}, Reason: executor.LeaseLossOwnerMismatch}, Err: typed})
}

// Public refusal intentionally contains no captured lease and cannot confer
// scheduler authority or a typed loss for an acquisition the caller never held.
type SchedulerTaskAuthorityRefusal struct {
	ErrorKind string `json:"error_kind"`
	Reason    string `json:"reason"`
	TaskID    string `json:"task_id"`
}

func DecodeSchedulerTaskAuthorityRefusal(raw json.RawMessage) (SchedulerTaskAuthorityRefusal, error) {
	return DecodeLifecycle[SchedulerTaskAuthorityRefusal](raw, schedulerLifecycleValid)
}
