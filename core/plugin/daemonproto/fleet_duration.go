package daemonproto

import (
	"encoding/json"
	"strings"
	"time"

	"wefthq.dev/weft/core/jsonstrict"
)

// FleetDurationVersion identifies the duration-only fleet responses.
const FleetDurationVersion = 1

// FleetLeaseResult carries the explicit fleet grant selection and validity.
type FleetLeaseResult struct {
	Version   int                `json:"version"`
	NoWork    bool               `json:"no_work"`
	Grant     *WorkerLeaseResult `json:"grant,omitempty"`
	Remaining time.Duration      `json:"remaining_ns,omitempty"`
}

// FleetWorkerAck echoes the exact acquisition affected by a worker request.
type FleetWorkerAck struct {
	Version int `json:"version"`
	WorkerExecutionBinding
}

// FleetRenewalAck carries the validity remaining on the coordinator's clock.
type FleetRenewalAck struct {
	FleetWorkerAck
	Remaining time.Duration `json:"remaining_ns"`
}

// Mask the embedded binding's marshaler so acknowledgment fields stay on the wire.
func (a FleetWorkerAck) MarshalJSON() ([]byte, error) {
	type plain FleetWorkerAck
	return MarshalWorkerRunFrame(struct {
		plain
		MarshalJSON struct{} `json:"-"`
	}{plain: plain(a)})
}

func (a FleetRenewalAck) MarshalJSON() ([]byte, error) {
	type plain FleetRenewalAck
	return MarshalWorkerRunFrame(struct {
		plain
		MarshalJSON struct{} `json:"-"`
	}{plain: plain(a)})
}

func DecodeFleetLeaseResult(raw json.RawMessage, request WorkerLeaseParams) (FleetLeaseResult, error) {
	var original struct {
		Version   int             `json:"version"`
		NoWork    *bool           `json:"no_work"`
		Grant     json.RawMessage `json:"grant"`
		Remaining json.RawMessage `json:"remaining_ns"`
	}
	if err := DecodeClosed(raw, &original); err != nil {
		return FleetLeaseResult{}, err
	}
	result := FleetLeaseResult{Version: original.Version}
	if result.Version != FleetDurationVersion || original.NoWork == nil {
		return FleetLeaseResult{}, Error(CodeInvalidParams, "invalid fleet lease selection")
	}
	result.NoWork = *original.NoWork
	if result.NoWork {
		if len(original.Grant) != 0 || len(original.Remaining) != 0 {
			return FleetLeaseResult{}, Error(CodeInvalidParams, "no-work reply carries grant data")
		}
		return result, nil
	}

	var grant struct {
		WorkerLeaseResult
		TaskToken json.RawMessage `json:"task_token"`
	}
	if err := jsonstrict.Decode(original.Grant, &grant, jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth), jsonstrict.WithMaxBytes(jsonstrict.OpenMaxBytes)); err != nil {
		return FleetLeaseResult{}, err
	}
	lease := grant.WorkerLeaseResult
	if len(grant.TaskToken) != 0 || strings.TrimSpace(lease.ExecutionID) == "" || lease.Run.Placement != "pool" ||
		lease.RunContractVersion != request.RunContractVersion || lease.ProcessDrainVersion != request.ProcessDrainVersion || lease.ProcessHost != request.ProcessHost {
		return FleetLeaseResult{}, Error(CodeInvalidParams, "invalid fleet grant binding or selection")
	}
	if err := ValidateProcessRecoverySelection(original.Grant); err != nil {
		return FleetLeaseResult{}, err
	}
	if err := validateWorkerLeaseGrant(original.Grant, lease); err != nil {
		return FleetLeaseResult{}, err
	}
	if err := json.Unmarshal(original.Remaining, &result.Remaining); err != nil || result.Remaining <= 0 || result.Remaining > lease.LeaseTimeout {
		return FleetLeaseResult{}, Error(CodeInvalidParams, "invalid fleet grant duration")
	}
	result.Grant = &lease
	return result, nil
}

// MatchesFleetBinding checks a complete, internally consistent binding and its exact echo.
func (b WorkerExecutionBinding) MatchesFleetBinding(want WorkerExecutionBinding) bool {
	return b.Run != nil && b.Lease != nil && want.Run != nil && want.Lease != nil &&
		b.ExecutionID != "" && b.ExecutionID == want.ExecutionID && b.Run.Validate() == nil &&
		b.RunContractVersion == want.RunContractVersion && *b.Lease == b.Run.Lease &&
		*b.Lease == *want.Lease && b.Run.Equal(*want.Run)
}

func DecodeFleetWorkerAck(raw json.RawMessage, want WorkerExecutionBinding) (FleetWorkerAck, error) {
	var ack FleetWorkerAck
	if err := DecodeClosed(raw, &ack); err != nil {
		return FleetWorkerAck{}, err
	}
	return ack, ack.validate(want)
}

func DecodeFleetRenewalAck(raw json.RawMessage, want WorkerExecutionBinding) (FleetRenewalAck, error) {
	var ack FleetRenewalAck
	if err := DecodeClosed(raw, &ack); err != nil {
		return FleetRenewalAck{}, err
	}
	if ack.Remaining <= 0 {
		return FleetRenewalAck{}, Error(CodeInvalidParams, "invalid fleet renewal duration")
	}
	return ack, ack.validate(want)
}

func (a FleetWorkerAck) validate(want WorkerExecutionBinding) error {
	if a.Version != FleetDurationVersion || !a.MatchesFleetBinding(want) {
		return Error(CodeInvalidParams, "invalid fleet acknowledgment binding")
	}
	return nil
}
