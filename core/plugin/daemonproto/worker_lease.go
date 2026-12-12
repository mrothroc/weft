package daemonproto

import (
	"fmt"
	"reflect"
	"time"

	"encoding/json"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/jsonstrict"
)

const MethodWorkerLease = "worker_lease"

// WorkerLeaseParams negotiates identity before any grant is allocated.
type WorkerLeaseParams struct {
	ProcessDrainVersion int                 `json:"process_drain_version"`
	ProcessHost         ProcessHostIdentity `json:"process_host"`
	RunContractVersion  int                 `json:"run_contract_version"`
}

func DecodeWorkerLeaseParams(raw json.RawMessage) (WorkerLeaseParams, error) {
	var p WorkerLeaseParams
	if err := DecodeParams(raw, &p, "worker_lease"); err != nil {
		return p, err
	}
	if !SupportedWorkerRunContract(p.RunContractVersion) {
		return p, Error(CodeInvalidParams, "worker_lease requires supported run_contract_version before grant")
	}
	return p, nil
}

// WorkerLeaseResult is the worker_lease response: the wire form of a
// fully-hydrated executor.TaskLease (TaskSpec is the hydrated quest JSON
// frozen at enqueue/lease time).
//
// The in-memory executor.TaskLease.TaskToken carries json:"-" (it must never
// be persisted), so the wire shape declares the token explicitly here as the
// task_token field: remote worker modes receive it from their scheduler
// backend; the local plugin never issues one and leaves it empty (omitempty —
// absent on the wire). It maps to the neutral in-memory TaskToken field below.
type WorkerLeaseResult struct {
	ParkedStart         *WorkerParkedStart        `json:"parked_start,omitempty"`
	ProcessDrainVersion int                       `json:"process_drain_version"`
	ProcessHost         ProcessHostIdentity       `json:"process_host"`
	RunContractVersion  int                       `json:"run_contract_version"`
	Run                 executor.RunBinding       `json:"run_binding"`
	ExecutionID         string                    `json:"execution_id,omitempty"`
	LeaseGeneration     string                    `json:"lease_generation"`
	LeaseToken          string                    `json:"lease_token"`
	TaskID              string                    `json:"task_id"`
	TaskSpec            json.RawMessage           `json:"task_spec"`
	Contract            executor.TaskContract     `json:"contract"`
	LeaseTimeout        time.Duration             `json:"lease_timeout"`
	RequiredEngine      string                    `json:"required_engine,omitempty"`
	Workflow            *executor.WorkflowSpec    `json:"workflow,omitempty"`
	ResumeDecisions     []executor.ResumeDecision `json:"decision_context,omitempty"`
	TaskToken           string                    `json:"task_token,omitempty"` // wire form of the task-scoped executor.TaskLease.TaskToken (json:"-" in memory)
}

// ToTaskLease converts the wire lease back to the host's in-memory lease.
func (l WorkerLeaseResult) ToTaskLease() executor.TaskLease {
	var start *executor.ParkedStart
	if l.ParkedStart != nil && l.ParkedStart.Start != nil {
		copy := *l.ParkedStart.Start
		start = &copy
	}
	return executor.TaskLease{
		ParkedStart:     start,
		Run:             l.Run,
		LeaseToken:      l.LeaseToken,
		LeaseGeneration: l.LeaseGeneration,
		ExecutionID:     l.ExecutionID,
		TaskID:          l.TaskID,
		TaskSpec:        l.TaskSpec,
		Contract:        l.Contract,
		LeaseTimeout:    l.LeaseTimeout,
		RequiredEngine:  l.RequiredEngine,
		Workflow:        l.Workflow,
		ResumeDecisions: l.ResumeDecisions,
		TaskToken:       l.TaskToken,
	}
}

// WorkerLeaseResultFromTaskLease converts a plugin-produced lease to its wire
// form. The task token is intentionally not copied: local mode never issues
// one, and the token is wire-level only.
func WorkerLeaseResultFromTaskLease(l *executor.TaskLease) WorkerLeaseResult {
	var marker *WorkerParkedStart
	if l.ParkedStart != nil {
		copy := *l.ParkedStart
		marker = &WorkerParkedStart{Version: 1, Kind: "parked", Start: &copy}
	}
	return WorkerLeaseResult{
		ParkedStart:        marker,
		RunContractVersion: WorkerBindingContractVersion(l.Run), Run: l.Run,
		LeaseToken:      l.LeaseToken,
		LeaseGeneration: l.LeaseGeneration,
		ExecutionID:     l.ExecutionID,
		TaskID:          l.TaskID,
		TaskSpec:        l.TaskSpec,
		Contract:        l.Contract,
		LeaseTimeout:    l.LeaseTimeout,
		RequiredEngine:  l.RequiredEngine,
		Workflow:        l.Workflow,
		ResumeDecisions: l.ResumeDecisions,
	}
}

// DecodeWorkerLease decodes a lease result, preserving the both-empty no-work encoding.
// Empty and null successful results retain that encoding for older peers.
func DecodeWorkerLease(raw json.RawMessage) (WorkerLeaseResult, error) {
	var p WorkerLeaseResult
	if len(raw) == 0 || string(raw) == "null" {
		return p, nil
	}
	if err := jsonstrict.Decode(raw, &p, jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth), jsonstrict.WithMaxBytes(jsonstrict.OpenMaxBytes)); err != nil {
		return WorkerLeaseResult{}, ErrorWithKind(CodeInternal, fmt.Sprintf("decode worker_lease result: %v", err), ErrorKindMalformedLease)
	}
	var extension struct {
		ParkedStart json.RawMessage `json:"parked_start"`
	}
	if err := json.Unmarshal(raw, &extension); err != nil {
		return WorkerLeaseResult{}, err
	}
	if field := extension.ParkedStart; field != nil && (!exactContinuationObject(field, p.ParkedStart) || p.ValidateContinuation(true) != nil) {
		return WorkerLeaseResult{}, ErrorWithKind(CodeInternal, "invalid worker lease continuation", ErrorKindMalformedLease)
	}
	if (p.LeaseToken == "") != (p.TaskID == "") {
		field := "lease_token"
		if p.TaskID == "" {
			field = "task_id"
		}
		return WorkerLeaseResult{}, ErrorWithKind(CodeInternal, "worker_lease result missing "+field, ErrorKindMalformedLease)
	}
	if p.LeaseToken != "" || p.TaskID != "" || p.ExecutionID != "" || p.LeaseGeneration != "" || !p.Run.Equal(executor.RunBinding{}) || p.LeaseTimeout != 0 || p.RequiredEngine != "" || p.TaskToken != "" || p.Workflow != nil || len(p.ResumeDecisions) > 0 || (len(p.TaskSpec) > 0 && string(p.TaskSpec) != "null") || !reflect.DeepEqual(p.Contract, executor.TaskContract{}) {
		if err := validateWorkerLeaseGrant(raw, p); err != nil {
			return WorkerLeaseResult{}, err
		}
		// No-work responses have no acquired binding and retain the v1 encoding.
	} else if p.RunContractVersion != 0 && p.RunContractVersion != RunContractVersion {
		return WorkerLeaseResult{}, ErrorWithKind(CodeInternal, "worker_lease requires run_contract_version 1", ErrorKindMalformedLease)
	}
	return p, nil
}

// WorkerParkedStart is required for every negotiated predecessor. A positive
// ordinary marker distinguishes plain work from a stripped continuation.
type WorkerParkedStart struct {
	Version int                   `json:"version"`
	Kind    string                `json:"kind"`
	Start   *executor.ParkedStart `json:"start,omitempty"`
}

// ValidateContinuation checks selection against the accepted registration.
// Both grant preparation and acquisition must call it before using the lease.
func (l WorkerLeaseResult) ValidateContinuation(negotiated bool) error {
	marker := l.ParkedStart
	required := negotiated && l.Run.PredecessorRunID != ""
	if !required && marker == nil {
		return nil
	}
	if required && marker != nil && marker.Version == 1 && l.LeaseToken != "" && l.Run.Placement == "pool" {
		switch marker.Kind {
		case "ordinary":
			if marker.Start == nil {
				return nil
			}
		case "parked":
			if marker.Start != nil {
				lease := l.ToTaskLease()
				lease.CapturePark = true
				if marker.Start.Validate(lease) == nil {
					return nil
				}
			}
		}
	}
	return ErrorWithKind(CodeInternal, "worker lease continuation selection mismatch", ErrorKindMalformedLease)
}

func validateWorkerLeaseGrant(raw json.RawMessage, p WorkerLeaseResult) error {
	if err := ValidateWorkerRunJSON(raw); err != nil {
		return err
	}
	if ValidateWorkerRunFrame(p.RunContractVersion, p.Run) != nil {
		return ErrorWithKind(CodeInternal, "worker_lease requires run_contract_version 1", ErrorKindMalformedLease)
	}
	if _, err := executor.CheckLeaseExecution(p.ToTaskLease()); err != nil {
		return ExecutionRefusal(err)
	}
	if p.Run.Placement == "pool" {
		var envelope struct {
			Contract json.RawMessage `json:"contract"`
		}
		if err := jsonstrict.Project(raw, &envelope, jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth), jsonstrict.WithMaxBytes(jsonstrict.OpenMaxBytes)); err != nil {
			return err
		}
		if len(envelope.Contract) > 0 && string(envelope.Contract) != "null" {
			if err := ValidatePoolExecutionContract(envelope.Contract); err != nil {
				return err
			}
		}
	}
	if err := executor.ValidateRunBindingForLease(p.ToTaskLease()); err != nil {
		return ErrorWithKind(CodeInternal, err.Error(), ErrorKindMalformedLease)
	}
	return nil
}
