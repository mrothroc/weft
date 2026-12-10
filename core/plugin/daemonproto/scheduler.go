package daemonproto

import (
	"time"

	"wefthq.dev/weft/core/executor"
)

// Scheduler-frontier protocol method names (lease-token keyed). Served by the
// plugin's bridge_daemon_scheduler.go handlers; driven by the host's
// pluginSchedulerBackend (daemon.Queue + daemon.ScopeProvider).
const (
	MethodSchedulerLease               = "scheduler_lease"
	MethodSchedulerAck                 = "scheduler_ack"
	MethodSchedulerFail                = "scheduler_fail"
	MethodSchedulerNack                = "scheduler_nack"
	MethodSchedulerExtend              = "scheduler_extend"
	MethodSchedulerScopeRecompute      = "scheduler_scope_recompute"
	MethodSchedulerScopeCurrent        = "scheduler_scope_current"
	MethodSchedulerScopeOnItemComplete = "scheduler_scope_on_item_complete"
	MethodSchedulerGateEvaluation      = "scheduler_gate_evaluation"
)

// SchedulerLeaseParams carries the public frontier selection record.
type SchedulerLeaseParams struct {
	Version           int            `json:"version"`
	Window            FrontierWindow `json:"window"`
	Action            string         `json:"action,omitempty"`
	ReservationID     string         `json:"reservation_id,omitempty"`
	ProviderNamespace string         `json:"provider_namespace,omitempty"`
	RepoRoot          string         `json:"repo_root,omitempty"`
	ProducerID        string         `json:"producer_id,omitempty"`
	RequestDigest     string         `json:"request_digest,omitempty"`
}

// SchedulerWorkLease returns a captured acquisition and provider-owned work.
// Payload is opaque to the protocol; the queue's authority remains host-owned.
type SchedulerWorkLease struct {
	Version     int                  `json:"version"`
	Acquisition SchedulerAcquisition `json:"acquisition"`
	LeaseToken  string               `json:"lease_token"`
	Item        WorkItem             `json:"item"`
	ExpiresAt   time.Time            `json:"expires_at"`
	Attempt     int                  `json:"attempt"`
}

// SchedulerLeaseTokenParams is the request shape for scheduler_ack.
type SchedulerLeaseTokenParams struct {
	Version     int                  `json:"version"`
	Acquisition SchedulerAcquisition `json:"acquisition"`
}

// SchedulerFailParams is the scheduler_fail request.
type SchedulerFailParams struct {
	Version       int                  `json:"version"`
	Acquisition   SchedulerAcquisition `json:"acquisition"`
	EffectID      string               `json:"effect_id"`
	CommandDigest string               `json:"command_digest"`
	Reason        string               `json:"reason"`
}

// SchedulerNackParams is the scheduler_nack request (non-terminal release).
type SchedulerNackParams struct {
	Version     int                  `json:"version"`
	Acquisition SchedulerAcquisition `json:"acquisition"`
	Reason      string               `json:"reason"`
}

// SchedulerExtendParams is the scheduler_extend request (By is integer-ns,
// consistent with the transport's duration convention).
type SchedulerExtendParams struct {
	Version     int                  `json:"version"`
	Acquisition SchedulerAcquisition `json:"acquisition"`
	By          time.Duration        `json:"by"`
}

// SchedulerExtendResult is the scheduler_extend response.
type SchedulerExtendResult struct {
	Version     int                  `json:"version"`
	Acquisition SchedulerAcquisition `json:"acquisition"`
	ExpiresAt   time.Time            `json:"expires_at"`
}

// SchedulerScopeResult is the response of scheduler_scope_recompute and
// scheduler_scope_current.
type SchedulerScopeResult struct {
	FrontierIDs []string `json:"frontier_ids"`
}

// SchedulerOnItemCompleteParams is the scheduler_scope_on_item_complete request.
type SchedulerOnItemCompleteParams struct {
	ItemKey string `json:"item_key"`
	ScopeID string `json:"scope_id"`
}

// SchedulerOnItemCompleteResult is the scheduler_scope_on_item_complete response.
type SchedulerOnItemCompleteResult struct {
	ScopeChanged bool     `json:"scope_changed"`
	FrontierIDs  []string `json:"frontier_ids"`
}

// SchedulerGateEvaluationParams describes the legacy acquisition-less audit
// message using the same neutral core record as guarded lifecycle commands.
// Publishing its shape does not authorize the legacy mutation endpoint.
type SchedulerGateEvaluationParams struct {
	Record executor.GateEvaluationRecord `json:"record"`
}
