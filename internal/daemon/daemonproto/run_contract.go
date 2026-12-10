package daemonproto

import (
	"fmt"

	"encoding/json"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/core/plugin/daemonproto"
)

const (
	RunContractVersion            = daemonproto.RunContractVersion
	WorkerRunContractVersion      = daemonproto.WorkerRunContractVersion
	MethodRunContract             = daemonproto.MethodRunContract
	MethodEnqueue                 = daemonproto.MethodEnqueue
	PoolAdmissionDedupContract    = daemonproto.PoolAdmissionDedupContract
	MethodWorkerResolveRunBinding = "worker_resolve_run_binding"
)

type RunContractResult = daemonproto.RunContractResult
type EnqueueParams = daemonproto.EnqueueParams
type EnqueueResult = daemonproto.EnqueueResult

var (
	DecodeRunContractResult         = daemonproto.DecodeRunContractResult
	DecodeEnqueueParams             = daemonproto.DecodeEnqueueParams
	DecodeEnqueueResult             = daemonproto.DecodeEnqueueResult
	DecodeEnqueueResultForNamespace = daemonproto.DecodeEnqueueResultForNamespace
)

// WorkerResolveRunBindingParams addresses an existing authenticated grant; it never acquires one.
type WorkerResolveRunBindingParams struct {
	ProcessDrainVersion int                             `json:"process_drain_version"`
	ProcessHost         daemonproto.ProcessHostIdentity `json:"process_host"`
	RunContractVersion  int                             `json:"run_contract_version"`
	ExecutionID         string                          `json:"execution_id"`
	Lease               executor.LeaseRef               `json:"lease"`
}
type WorkerResolveRunBindingResult struct {
	ProcessDrainVersion int                             `json:"process_drain_version"`
	ProcessHost         daemonproto.ProcessHostIdentity `json:"process_host"`
	RunContractVersion  int                             `json:"run_contract_version"`
	Run                 executor.RunBinding             `json:"run_binding"`
}

func DecodeWorkerResolveRunBindingParams(raw json.RawMessage) (WorkerResolveRunBindingParams, error) {
	var p WorkerResolveRunBindingParams
	if err := DecodeParams(raw, &p, "worker_resolve_run_binding"); err != nil {
		return p, err
	}
	if !SupportedWorkerRunContract(p.RunContractVersion) || p.ExecutionID == "" || p.Lease.Token == "" || p.Lease.Generation == "" {
		return p, daemonproto.Error(daemonproto.CodeInvalidParams, "worker_resolve_run_binding requires a supported contract and complete saved grant")
	}
	return p, nil
}
func DecodeWorkerResolveRunBindingResult(raw json.RawMessage, ref executor.LeaseRef) (WorkerResolveRunBindingResult, error) {
	var p WorkerResolveRunBindingResult
	if err := jsonstrict.Decode(raw, &p); err != nil {
		return p, err
	}
	if err := validateWorkerRunJSON(raw); err != nil {
		return p, err
	}
	if err := p.Validate(ref); err != nil {
		return p, err
	}
	return p, nil
}

// Validate requires an exact resolved echo of the requested saved grant.
func (p WorkerResolveRunBindingResult) Validate(ref executor.LeaseRef) error {
	if validateWorkerRunFrame(p.RunContractVersion, p.Run) != nil || p.Run.Validate() != nil || p.Run.Lease != ref {
		return fmt.Errorf("saved run binding acknowledgment mismatch")
	}
	return nil
}
