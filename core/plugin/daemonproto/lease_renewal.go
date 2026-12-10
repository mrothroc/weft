package daemonproto

import (
	"encoding/json"
	"strings"
)

// These lease mutations carry the existing immutable execution binding.
const (
	MethodWorkerRenew                 = "worker_renew"
	MethodWorkerDecline               = "worker_decline"
	MethodWorkerHoldWorkspaceRecovery = "worker_hold_workspace_recovery"
)

type WorkerHoldWorkspaceRecoveryParams struct {
	WorkerExecutionBinding
	Reason         string `json:"reason"`
	RuntimeLocator string `json:"runtime_locator"`
}

// DecodeWorkerRenewParams decodes the operation's request and requires lease.lease_token.
func DecodeWorkerRenewParams(raw json.RawMessage) (WorkerExecutionBinding, error) {
	var p WorkerExecutionBinding
	if err := DecodeParams(raw, &p, "worker"); err != nil {
		return WorkerExecutionBinding{}, err
	}
	if p.Lease == nil || p.Lease.Token == "" {
		return WorkerExecutionBinding{}, Error(CodeInvalidParams, "worker_renew requires lease.lease_token")
	}
	return p, nil
}

// DecodeWorkerDeclineParams decodes the operation's request and requires lease.lease_token.
func DecodeWorkerDeclineParams(raw json.RawMessage) (WorkerExecutionBinding, error) {
	var p WorkerExecutionBinding
	if err := DecodeParams(raw, &p, "worker"); err != nil {
		return WorkerExecutionBinding{}, err
	}
	if p.Lease == nil || p.Lease.Token == "" {
		return WorkerExecutionBinding{}, Error(CodeInvalidParams, "worker_decline requires lease.lease_token")
	}
	return p, nil
}

// DecodeWorkerHoldWorkspaceRecoveryParams checks the closed recovery report.
func DecodeWorkerHoldWorkspaceRecoveryParams(raw json.RawMessage) (WorkerHoldWorkspaceRecoveryParams, error) {
	var p WorkerHoldWorkspaceRecoveryParams
	if err := DecodeParams(raw, &p, "worker"); err != nil {
		return WorkerHoldWorkspaceRecoveryParams{}, err
	}
	switch {
	case p.Lease == nil || strings.TrimSpace(p.Lease.Token) == "":
		return WorkerHoldWorkspaceRecoveryParams{}, Error(CodeInvalidParams, "worker_hold_workspace_recovery requires lease.lease_token")
	case strings.TrimSpace(p.Lease.Generation) == "":
		return WorkerHoldWorkspaceRecoveryParams{}, Error(CodeInvalidParams, "worker_hold_workspace_recovery requires lease.lease_generation")
	case strings.TrimSpace(p.ExecutionID) == "":
		return WorkerHoldWorkspaceRecoveryParams{}, Error(CodeInvalidParams, "worker_hold_workspace_recovery requires execution_id")
	case !ValidWorkspaceRecoveryReason(p.Reason):
		return WorkerHoldWorkspaceRecoveryParams{}, Error(CodeInvalidParams, "worker_hold_workspace_recovery requires valid reason")
	case !ValidWorkspaceRecoveryPath(p.RuntimeLocator):
		return WorkerHoldWorkspaceRecoveryParams{}, Error(CodeInvalidParams, "worker_hold_workspace_recovery requires valid runtime_locator")
	}
	return p, nil
}
