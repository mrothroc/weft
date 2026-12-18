package daemonproto

import (
	"encoding/json"
	"time"

	"wefthq.dev/weft/core/executor"
	coreresult "wefthq.dev/weft/core/result"
)

const (
	MethodSchedulerLifecycleContract = "scheduler_lifecycle_contract"
	MethodSchedulerLifecycleApply    = "scheduler_lifecycle_apply"
	MethodSchedulerLeaseLost         = "scheduler_lease_lost"
	SchedulerLifecycleContract       = "scheduler-acquisition-effects-v1"
)

type SchedulerAcquisition struct {
	AcquisitionID     string            `json:"acquisition_id"`
	TaskID            string            `json:"task_id"`
	RepoRoot          string            `json:"repo_root"`
	ProviderNamespace string            `json:"provider_namespace"`
	Lease             SchedulerLeaseRef `json:"lease"`
}
type SchedulerLeaseRef struct {
	Token      string `json:"token"`
	Generation string `json:"generation"`
}

type SchedulerLifecycleContractResult struct {
	Version           int    `json:"version"`
	Contract          string `json:"contract"`
	ProviderNamespace string `json:"provider_namespace"`
	LeaseIdentity     string `json:"lease_identity"`
	Receipts          string `json:"receipts"`
	Progress          string `json:"progress"`
	Retention         string `json:"retention"`
}

// The command is a closed union. Pointer fields distinguish required empty
// strings/zero progress from omission; null is refused by decodeLifecycle.
type SchedulerLifecycleCommand struct {
	Kind         string                         `json:"kind"`
	Summary      *string                        `json:"summary,omitempty"`
	Reason       *string                        `json:"reason,omitempty"`
	Percentage   *int                           `json:"percentage,omitempty"`
	Notes        *string                        `json:"notes,omitempty"`
	From         *string                        `json:"from,omitempty"`
	State        *string                        `json:"state,omitempty"`
	Record       *executor.GateEvaluationRecord `json:"record,omitempty"`
	Event        *executor.EscalationEvent      `json:"event,omitempty"`
	ExecutorName *string                        `json:"executor_name,omitempty"`
}

type SchedulerLifecycleApplyParams struct {
	Version       int                       `json:"version"`
	Acquisition   SchedulerAcquisition      `json:"acquisition"`
	EffectID      string                    `json:"effect_id"`
	CommandDigest string                    `json:"command_digest"`
	Command       SchedulerLifecycleCommand `json:"command"`
}
type SchedulerLifecycleReceipt struct {
	Version           int       `json:"version"`
	AcquisitionID     string    `json:"acquisition_id"`
	TaskID            string    `json:"task_id"`
	ProviderNamespace string    `json:"provider_namespace"`
	EffectID          string    `json:"effect_id"`
	CommandDigest     string    `json:"command_digest"`
	AppliedGeneration string    `json:"applied_generation"`
	Kind              string    `json:"kind"`
	Result            string    `json:"result"`
	AcknowledgedAt    time.Time `json:"acknowledged_at"`
	SessionID         *string   `json:"session_id,omitempty"`
	State             *string   `json:"state,omitempty"`
	PauseID           *string   `json:"pause_id,omitempty"`
}
type SchedulerLifecycleApplyResult struct {
	Version     int                       `json:"version"`
	Acquisition SchedulerAcquisition      `json:"acquisition"`
	Receipt     SchedulerLifecycleReceipt `json:"receipt"`
}
type SchedulerAcquisitionAckResult struct {
	Version     int                  `json:"version"`
	Acquisition SchedulerAcquisition `json:"acquisition"`
	Operation   string               `json:"operation"`
	Result      string               `json:"result"`
}
type SchedulerLeaseLostParams SchedulerNackParams

func SchedulerLifecycleMethods() []string {
	return []string{MethodSchedulerLease, MethodSchedulerExtend, MethodSchedulerAck, MethodSchedulerFail, MethodSchedulerNack, MethodSchedulerLeaseLost, MethodSchedulerLifecycleApply}
}
func ValidSchedulerExpiry(at time.Time) bool {
	_, offset := at.Zone()
	return !at.IsZero() && at.Year() >= 1 && at.Year() <= 9999 && offset == 0
}

func ValidSchedulerAcquisition(a SchedulerAcquisition) bool {
	return ValidLifecycleID(a.AcquisitionID) && ValidLifecycleID(a.TaskID) && ValidLifecycleID(a.RepoRoot) && ValidLifecycleID(a.ProviderNamespace) && ValidLifecycleID(a.Lease.Token) && ValidLifecycleGeneration(a.Lease.Generation)
}

func validSchedulerCommand(c SchedulerLifecycleCommand) bool {
	count := 0
	for _, yes := range []bool{c.Summary != nil, c.Reason != nil, c.Percentage != nil, c.Notes != nil, c.From != nil, c.State != nil, c.Record != nil, c.Event != nil, c.ExecutorName != nil} {
		if yes {
			count++
		}
	}
	switch c.Kind {
	case "complete":
		return count == 1 && c.Summary != nil
	case "fail":
		return count == 1 && c.Reason != nil && ValidLifecycleID(*c.Reason)
	case "progress":
		return count == 2 && c.Percentage != nil && c.Notes != nil && *c.Percentage >= 0 && *c.Percentage <= 100
	case "workflow_state":
		return count == 2 && c.From != nil && c.State != nil && ValidLifecycleID(*c.State)
	case "gate_evaluation":
		return count == 1 && c.Record != nil && validSchedulerGateEvaluation(SchedulerGateEvaluationParams{Record: *c.Record})
	case "escalate":
		return count == 1 && c.Event != nil && ValidLifecycleID(c.Event.Question)
	case "session_begin":
		return count == 1 && c.ExecutorName != nil && ValidLifecycleID(*c.ExecutorName)
	}
	return false
}

func SchedulerLifecycleCommandDigest(a SchedulerAcquisition, c SchedulerLifecycleCommand) (string, error) {
	if !ValidSchedulerAcquisition(a) || !validSchedulerCommand(c) {
		return "", LifecycleInvalid("scheduler_command")
	}
	// Bearer authority is checked separately; it never appears in receipt bytes.
	a.Lease.Token = ""
	raw, err := json.Marshal(struct {
		Version     int                       `json:"version"`
		Acquisition SchedulerAcquisition      `json:"acquisition"`
		Command     SchedulerLifecycleCommand `json:"command"`
	}{1, a, c})
	if err != nil {
		return "", err
	}
	return DispatchRequestDigest(raw)
}

func validSchedulerReceipt(r SchedulerLifecycleReceipt) bool {
	if r.Version != 1 || !ValidLifecycleID(r.AcquisitionID) || !ValidLifecycleID(r.TaskID) || !ValidLifecycleID(r.ProviderNamespace) || !ValidLifecycleID(r.EffectID) || !ValidLifecycleDigest(r.CommandDigest) || !ValidLifecycleGeneration(r.AppliedGeneration) || r.Result != "applied" || r.AcknowledgedAt.IsZero() {
		return false
	}
	_, offset := r.AcknowledgedAt.Zone()
	if offset != 0 {
		return false
	}
	switch r.Kind {
	case "session_begin":
		return r.SessionID != nil && ValidLifecycleID(*r.SessionID) && r.State == nil && r.PauseID == nil
	case "workflow_state":
		return r.State != nil && ValidLifecycleID(*r.State) && r.SessionID == nil && r.PauseID == nil
	case "escalate":
		return r.PauseID != nil && ValidLifecycleID(*r.PauseID) && r.SessionID == nil && r.State == nil
	case "complete", "fail", "progress", "gate_evaluation":
		return r.SessionID == nil && r.State == nil && r.PauseID == nil
	}
	return false
}

func schedulerLifecycleValid(value any) (bool, bool) {
	switch p := value.(type) {
	case SchedulerGateEvaluationParams:
		return validSchedulerGateEvaluation(p), true
	case SchedulerTaskAuthorityRefusal:
		return p.ErrorKind == ErrorKindLifecycleFenced && p.Reason == "acquisition_required" && ValidLifecycleID(p.TaskID), true
	case schedulerFencingDetails:
		validReason := p.Reason == "replaced" || p.Reason == "expired" || p.Reason == "revoked" || p.Reason == "settled" || p.Reason == "unknown"
		return p.ErrorKind == ErrorKindLifecycleFenced && ValidLifecycleID(p.ProviderNamespace) && ValidLifecycleID(p.TaskID) && ValidLifecycleID(p.AcquisitionID) && ValidLifecycleGeneration(p.Generation) && validReason, true
	case SchedulerAcquisition:
		return ValidSchedulerAcquisition(p), true
	case SchedulerLifecycleContractResult:
		return p.Version == 1 && p.Contract == SchedulerLifecycleContract && ValidLifecycleID(p.ProviderNamespace) && p.LeaseIdentity == "token-generation-v1" && p.Receipts == "atomic-effect-v1" && p.Progress == "acquisition-bound-v1" && p.Retention == "authority-lifetime", true
	case SchedulerLeaseParams:
		return validSchedulerLeaseParams(p), true
	case SchedulerWorkLease:
		return p.Version == 1 && ValidSchedulerAcquisition(p.Acquisition) && p.LeaseToken == p.Acquisition.Lease.Token && p.Item.Key == p.Acquisition.TaskID && ValidSchedulerExpiry(p.ExpiresAt) && p.Attempt > 0, true
	case SchedulerLeaseTokenParams:
		return p.Version == 1 && ValidSchedulerAcquisition(p.Acquisition), true
	case SchedulerExtendParams:
		return p.Version == 1 && ValidSchedulerAcquisition(p.Acquisition) && p.By > 0, true
	case SchedulerExtendResult:
		return p.Version == 1 && ValidSchedulerAcquisition(p.Acquisition) && ValidSchedulerExpiry(p.ExpiresAt), true
	case SchedulerNackParams:
		return p.Version == 1 && ValidSchedulerAcquisition(p.Acquisition) && ValidLifecycleID(p.Reason), true
	case SchedulerFailParams:
		d, e := SchedulerLifecycleCommandDigest(p.Acquisition, SchedulerLifecycleCommand{Kind: "fail", Reason: &p.Reason})
		return p.Version == 1 && e == nil && ValidLifecycleID(p.EffectID) && d == p.CommandDigest, true
	case SchedulerLeaseLostParams:
		validReason := p.Reason == string(executor.LeaseLossRenewalRefused) || p.Reason == string(executor.LeaseLossRenewalUnavailable) || p.Reason == string(executor.LeaseLossExpired) || p.Reason == string(executor.LeaseLossCancelled)
		return p.Version == 1 && ValidSchedulerAcquisition(p.Acquisition) && validReason, true
	case SchedulerLifecycleApplyParams:
		d, e := SchedulerLifecycleCommandDigest(p.Acquisition, p.Command)
		return p.Version == 1 && e == nil && ValidLifecycleID(p.EffectID) && d == p.CommandDigest, true
	case SchedulerLifecycleReceipt:
		return validSchedulerReceipt(p), true
	case SchedulerLifecycleApplyResult:
		r := p.Receipt
		return p.Version == 1 && ValidSchedulerAcquisition(p.Acquisition) && validSchedulerReceipt(r) && r.AcquisitionID == p.Acquisition.AcquisitionID && r.TaskID == p.Acquisition.TaskID && r.ProviderNamespace == p.Acquisition.ProviderNamespace && r.AppliedGeneration == p.Acquisition.Lease.Generation, true
	case SchedulerAcquisitionAckResult:
		return p.Version == 1 && ValidSchedulerAcquisition(p.Acquisition) && (p.Operation == MethodSchedulerAck && p.Result == "acknowledged" || (p.Operation == MethodSchedulerNack || p.Operation == MethodSchedulerLeaseLost) && p.Result == "revoked"), true
	}
	return false, false
}

func DecodeSchedulerAcquisition(raw json.RawMessage) (SchedulerAcquisition, error) {
	return DecodeLifecycle[SchedulerAcquisition](raw, schedulerLifecycleValid)
}
func DecodeSchedulerLifecycleContractParams(raw json.RawMessage) (DispatchLifecycleContractParams, error) {
	return DecodeDispatchLifecycleContractParams(raw)
}
func DecodeSchedulerLifecycleContractResult(raw json.RawMessage) (SchedulerLifecycleContractResult, error) {
	return DecodeLifecycle[SchedulerLifecycleContractResult](raw, schedulerLifecycleValid)
}
func DecodeSchedulerLeaseParams(raw json.RawMessage) (SchedulerLeaseParams, error) {
	p, err := DecodeLifecycle[SchedulerLeaseParams](raw, schedulerLifecycleValid)
	if err != nil {
		return p, err
	}
	if p.Version == 1 {
		var object map[string]json.RawMessage
		if err = json.Unmarshal(raw, &object); err != nil {
			return p, LifecycleInvalid("lease_version")
		}
		for _, key := range []string{"action", "reservation_id", "provider_namespace", "repo_root", "producer_id", "request_digest"} {
			if _, present := object[key]; present {
				return p, LifecycleInvalid("lease_version")
			}
		}
	}
	return p, nil
}
func DecodeSchedulerWorkLease(raw json.RawMessage) (SchedulerWorkLease, error) {
	return DecodeLifecycle[SchedulerWorkLease](raw, schedulerLifecycleValid)
}
func DecodeSchedulerAckParams(raw json.RawMessage) (SchedulerLeaseTokenParams, error) {
	return DecodeLifecycle[SchedulerLeaseTokenParams](raw, schedulerLifecycleValid)
}
func DecodeSchedulerNackParams(raw json.RawMessage) (SchedulerNackParams, error) {
	return DecodeLifecycle[SchedulerNackParams](raw, schedulerLifecycleValid)
}
func DecodeSchedulerLeaseLostParams(raw json.RawMessage) (SchedulerLeaseLostParams, error) {
	return DecodeLifecycle[SchedulerLeaseLostParams](raw, schedulerLifecycleValid)
}
func DecodeSchedulerFailParams(raw json.RawMessage) (SchedulerFailParams, error) {
	return DecodeLifecycle[SchedulerFailParams](raw, schedulerLifecycleValid)
}
func DecodeSchedulerExtendParams(raw json.RawMessage) (SchedulerExtendParams, error) {
	return DecodeLifecycle[SchedulerExtendParams](raw, schedulerLifecycleValid)
}
func DecodeSchedulerExtendResult(raw json.RawMessage) (SchedulerExtendResult, error) {
	return DecodeLifecycle[SchedulerExtendResult](raw, schedulerLifecycleValid)
}
func DecodeSchedulerLifecycleApplyParams(raw json.RawMessage) (SchedulerLifecycleApplyParams, error) {
	if err := RequireWorkflowStateFromParams(raw, "command.from", "workflow_state"); err != nil {
		return SchedulerLifecycleApplyParams{}, err
	}
	return DecodeLifecycle[SchedulerLifecycleApplyParams](raw, schedulerLifecycleValid)
}
func DecodeSchedulerLifecycleApplyResult(raw json.RawMessage) (SchedulerLifecycleApplyResult, error) {
	return DecodeLifecycle[SchedulerLifecycleApplyResult](raw, schedulerLifecycleValid)
}
func DecodeSchedulerLifecycleReceipt(raw json.RawMessage) (SchedulerLifecycleReceipt, error) {
	return DecodeLifecycle[SchedulerLifecycleReceipt](raw, schedulerLifecycleValid)
}
func DecodeSchedulerAcquisitionAckResult(raw json.RawMessage) (SchedulerAcquisitionAckResult, error) {
	return DecodeLifecycle[SchedulerAcquisitionAckResult](raw, schedulerLifecycleValid)
}

func validSchedulerGateEvaluation(p SchedulerGateEvaluationParams) bool {
	return ValidLifecycleID(p.Record.TaskID) &&
		coreresult.ValidateDisputeAcknowledgements(p.Record.DisputeAcknowledgements) == nil
}
