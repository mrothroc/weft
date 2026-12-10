package daemonproto

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"
)

const (
	// MethodWorkspaceRecoveryDiscardHeld is the audited operator discard of
	// one held built-in tmpdir recovery queue row. It never removes the
	// retained allocation and never returns the row to admission.
	MethodWorkspaceRecoveryDiscardHeld = "workspace_recovery_discard_held"

	ErrorKindTmpdirRecoveryConflict         = "tmpdir_recovery_conflict"
	ErrorKindTmpdirRecoveryProcessHeld      = "tmpdir_recovery_process_held"
	ErrorKindTmpdirRecoveryOperatorRequired = "tmpdir_recovery_operator_required"

	// TmpdirRecoveryHoldReason is the only held reason this discard accepts.
	TmpdirRecoveryHoldReason = "tmpdir_uncovered_changes"
)

// WorkspaceRecoveryDiscardHeldParams is one explicit operator intent, fenced on
// the lease generation and fingerprint that recovery-list reported. Actor
// identity comes from the provider's authentication, never this request.
type WorkspaceRecoveryDiscardHeldParams struct {
	LeaseFingerprint        string `json:"lease_fingerprint"`
	ExpectedLeaseGeneration string `json:"expected_lease_generation"`
	OperationID             string `json:"operation_id"`
	Reason                  string `json:"reason"`
}

type WorkspaceRecoveryDiscardHeldResult struct {
	Audit    WorkspaceRecoveryDiscardAudit `json:"audit"`
	Replayed bool                          `json:"replayed"`
}

// WorkspaceRecoveryDiscardAudit is the immutable receipt. RuntimeLocator names
// the allocation the operator still owns; the provider never deletes it.
type WorkspaceRecoveryDiscardAudit struct {
	AuditID          string    `json:"audit_id"`
	OperationID      string    `json:"operation_id"`
	Provider         string    `json:"provider"`
	LeaseFingerprint string    `json:"lease_fingerprint"`
	LeaseGeneration  string    `json:"lease_generation"`
	Actor            string    `json:"actor"`
	ActorSource      string    `json:"actor_source"`
	Reason           string    `json:"reason"`
	RecordedAt       time.Time `json:"recorded_at"`
	TaskID           string    `json:"task_id"`
	RunID            string    `json:"run_id,omitempty"`
	HoldReason       string    `json:"hold_reason"`
	RuntimeLocator   string    `json:"runtime_locator"`
	Disposition      string    `json:"disposition"`
	QueueStatus      string    `json:"queue_status"`
	TaskEffect       string    `json:"task_effect"`
}

func DecodeWorkspaceRecoveryDiscardHeldParams(raw json.RawMessage) (WorkspaceRecoveryDiscardHeldParams, error) {
	var p WorkspaceRecoveryDiscardHeldParams
	if _, err := decodeProcessHoldObject(raw, &p, "lease_fingerprint", "expected_lease_generation", "operation_id", "reason"); err != nil {
		return p, errors.New("invalid tmpdir recovery discard intent")
	}
	if !ValidLifecycleDigest(p.LeaseFingerprint) || !ValidLifecycleGeneration(p.ExpectedLeaseGeneration) ||
		!processHoldOperationID(p.OperationID) || !processHoldReason(p.Reason) {
		return p, errors.New("invalid tmpdir recovery discard intent")
	}
	return p, nil
}

func DecodeWorkspaceRecoveryDiscardAudit(raw json.RawMessage) (WorkspaceRecoveryDiscardAudit, error) {
	var a WorkspaceRecoveryDiscardAudit
	if _, err := decodeProcessHoldObject(raw, &a, "audit_id", "operation_id", "provider", "lease_fingerprint", "lease_generation", "actor", "actor_source", "reason", "recorded_at", "task_id", "hold_reason", "runtime_locator", "disposition", "queue_status", "task_effect"); err != nil {
		return a, errors.New("invalid tmpdir recovery discard audit")
	}
	for _, s := range []string{a.AuditID, a.Provider, a.Actor, a.TaskID} {
		if !processHoldLabel(s) {
			return a, errors.New("missing tmpdir recovery discard audit identity")
		}
	}
	if !processHoldOperationID(a.OperationID) || !ValidLifecycleDigest(a.LeaseFingerprint) ||
		!ValidLifecycleGeneration(a.LeaseGeneration) || !processHoldReason(a.Reason) || a.RecordedAt.IsZero() ||
		a.HoldReason != TmpdirRecoveryHoldReason || !ValidWorkspaceRecoveryPath(a.RuntimeLocator) ||
		a.Disposition != "operator_discarded" || a.QueueStatus != "failed" {
		return a, errors.New("invalid tmpdir recovery discard audit")
	}
	if a.ActorSource != "local_os_project_owner" || !validLocalActor(a.Actor) {
		return a, errors.New("invalid tmpdir recovery discard actor")
	}
	switch a.TaskEffect {
	case "released", "unchanged", "successor", "no_task":
	default:
		return a, errors.New("invalid tmpdir recovery discard task effect")
	}
	return a, nil
}

func DecodeWorkspaceRecoveryDiscardHeldResult(raw json.RawMessage) (WorkspaceRecoveryDiscardHeldResult, error) {
	var r WorkspaceRecoveryDiscardHeldResult
	fields, err := decodeProcessHoldObject(raw, &r, "audit", "replayed")
	if err != nil {
		return r, errors.New("invalid tmpdir recovery discard result")
	}
	a, err := DecodeWorkspaceRecoveryDiscardAudit(fields["audit"])
	if err != nil {
		return r, err
	}
	r.Audit = a
	return r, nil
}

func validLocalActor(actor string) bool {
	uid, err := strconv.ParseUint(strings.TrimPrefix(actor, "uid:"), 10, 64)
	return strings.HasPrefix(actor, "uid:") && err == nil && "uid:"+strconv.FormatUint(uid, 10) == actor
}
