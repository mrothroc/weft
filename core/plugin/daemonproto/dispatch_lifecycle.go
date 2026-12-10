package daemonproto

import (
	"context"
	"time"

	"wefthq.dev/weft/core/executor"
)

const (
	DispatchLifecycleVersion               = 1
	DispatchLifecycleContractResultVersion = 2
	DispatchLifecycleContract              = "dispatch-lifecycle-receipts-v1"
	MethodDispatchLifecycleContract        = "dispatch_lifecycle_contract"
	MethodDispatchLifecycleOpen            = "dispatch_lifecycle_open"
	MethodDispatchLifecycleRead            = "dispatch_lifecycle_read"
	MethodDispatchLifecycleApply           = "dispatch_lifecycle_apply"
	MethodWorkSessionReserve               = "work_session_reserve"
	MethodWorkSessionRelease               = "work_session_release"
	ErrorKindLifecycleRequired             = "provider_lifecycle_receipts_required"
	ErrorKindLifecycleFenced               = "dispatch_lifecycle_fenced"
	ErrorKindLifecycleConflict             = "dispatch_lifecycle_conflict"
	ErrorKindLifecycleNamespace            = "dispatch_lifecycle_namespace_changed"
	ErrorKindSessionOwnership              = "session_ownership_mismatch"
	ErrorKindSessionReserved               = "session_reserved"
	ErrorKindAdmissionPolicyRefused        = "dispatch_admission_policy_refused"
	// ErrorKindCompletionEvidenceUnsupported and ErrorKindDispatchModeUnsupported
	// are the provider's typed, pre-admission guarded-dispatch refusals.
	ErrorKindCompletionEvidenceUnsupported = "completion_evidence_unsupported"
	ErrorKindDispatchModeUnsupported       = "dispatch_mode_unsupported"
)

func DispatchLifecycleMethods() []string {
	return []string{MethodDispatchLifecycleOpen, MethodDispatchLifecycleRead, MethodDispatchLifecycleApply, MethodWorkSessionReserve, MethodWorkSessionRelease}
}

type DispatchLifecycleContractParams struct {
	Version int `json:"version"`
}
type DispatchLifecycleContractResult struct {
	Version           int      `json:"version"`
	Contract          string   `json:"contract"`
	ProviderNamespace string   `json:"provider_namespace"`
	Acceptance        string   `json:"acceptance"`
	SessionOwnership  string   `json:"session_ownership"`
	Retention         string   `json:"retention"`
	Methods           []string `json:"methods"`
	// Omit the unadvertised list when the checked host re-encodes a v1 reply.
	// Drop omitempty with "Remove v1 dispatch-lifecycle result acceptance once the external provider serves v2".
	GuardedDispatchModes []string `json:"guarded_dispatch_modes,omitempty"`
}

type DispatchLifecycleBinding struct {
	AuthorityID          string `json:"authority_id"`
	Scope                string `json:"scope"`
	AdmissionKey         string `json:"admission_key"`
	ProviderAdmissionKey string `json:"provider_admission_key"`
	RunID                string `json:"run_id"`
	InputDigest          string `json:"input_digest"`
	TaskID               string `json:"task_id"`
	EscalationID         string `json:"escalation_id"`
	SessionID            string `json:"session_id"`
	PreparationID        string `json:"preparation_id"`
	RepoRoot             string `json:"repo_root"`
}
type DispatchLifecycleHandle struct {
	Generation string `json:"generation"`
	ClaimID    string `json:"claim_id"`
	Token      string `json:"token"`
}
type DispatchLifecycleCommand struct {
	Kind   string  `json:"kind"`
	Reason *string `json:"reason,omitempty"`
	Actor  *string `json:"actor,omitempty"`
}
type DispatchSessionClosure struct {
	SessionID      string `json:"session_id"`
	PreparationID  string `json:"preparation_id"`
	RunID          string `json:"run_id"`
	PreviousStatus string `json:"previous_status"`
	Status         string `json:"status"`
}
type DispatchLifecycleReceipt struct {
	Version           int                      `json:"version"`
	Binding           DispatchLifecycleBinding `json:"binding"`
	EffectID          string                   `json:"effect_id"`
	Kind              string                   `json:"kind"`
	CommandDigest     string                   `json:"command_digest"`
	AppliedGeneration string                   `json:"applied_generation"`
	Result            string                   `json:"result"`
	AcknowledgedAt    time.Time                `json:"acknowledged_at"`
	RequestDigest     string                   `json:"request_digest"`
	RunAdmission      *executor.RunAdmission   `json:"run_admission,omitempty"`
	SessionClosure    *DispatchSessionClosure  `json:"session_closure,omitempty"`
}
type DispatchLifecycleOpenParams struct {
	Version                   int                      `json:"version"`
	Binding                   DispatchLifecycleBinding `json:"binding"`
	Generation                string                   `json:"generation"`
	ClaimID                   string                   `json:"claim_id"`
	OwnershipToken            string                   `json:"ownership_token"`
	ExpectedProviderNamespace string                   `json:"expected_provider_namespace"`
}
type DispatchLifecycleOpenResult struct {
	Version           int                      `json:"version"`
	Binding           DispatchLifecycleBinding `json:"binding"`
	Handle            DispatchLifecycleHandle  `json:"handle"`
	ProviderNamespace string                   `json:"provider_namespace"`
}
type DispatchLifecycleReadParams struct {
	Version                   int                      `json:"version"`
	Binding                   DispatchLifecycleBinding `json:"binding"`
	Handle                    DispatchLifecycleHandle  `json:"handle"`
	ExpectedProviderNamespace string                   `json:"expected_provider_namespace"`
}
type DispatchLifecycleReadResult struct {
	Version           int                        `json:"version"`
	Binding           DispatchLifecycleBinding   `json:"binding"`
	Handle            DispatchLifecycleHandle    `json:"handle"`
	ProviderNamespace string                     `json:"provider_namespace"`
	Phase             string                     `json:"phase"`
	Receipts          []DispatchLifecycleReceipt `json:"receipts"`
}
type DispatchLifecycleApplyParams struct {
	Version                   int                      `json:"version"`
	Binding                   DispatchLifecycleBinding `json:"binding"`
	Handle                    DispatchLifecycleHandle  `json:"handle"`
	EffectID                  string                   `json:"effect_id"`
	CommandDigest             string                   `json:"command_digest"`
	Command                   DispatchLifecycleCommand `json:"command"`
	ExpectedProviderNamespace string                   `json:"expected_provider_namespace"`
}
type DispatchLifecycleApplyResult struct {
	Version           int                      `json:"version"`
	Binding           DispatchLifecycleBinding `json:"binding"`
	Handle            DispatchLifecycleHandle  `json:"handle"`
	ProviderNamespace string                   `json:"provider_namespace"`
	Receipt           DispatchLifecycleReceipt `json:"receipt"`
}
type DispatchSessionBegin struct {
	TaskID          string            `json:"task_id"`
	RepoRoot        string            `json:"repo_root"`
	AgentID         string            `json:"agent_id"`
	ExecutionSource string            `json:"execution_source"`
	ReleaseID       string            `json:"release_id"`
	Metadata        map[string]string `json:"metadata"`
}
type WorkSessionReserveParams struct {
	Version                   int                  `json:"version"`
	PreparationID             string               `json:"preparation_id"`
	ExpectedProviderNamespace string               `json:"expected_provider_namespace"`
	Begin                     DispatchSessionBegin `json:"begin"`
}
type WorkSessionReserveResult struct {
	Version           int     `json:"version"`
	PreparationID     string  `json:"preparation_id"`
	ProviderNamespace string  `json:"provider_namespace"`
	SessionID         string  `json:"session_id"`
	OwnershipToken    string  `json:"ownership_token"`
	State             string  `json:"state"`
	RunID             *string `json:"run_id,omitempty"`
	AbandonEffectID   *string `json:"abandon_effect_id,omitempty"`
}
type WorkSessionReleaseParams struct {
	Version                   int    `json:"version"`
	PreparationID             string `json:"preparation_id"`
	SessionID                 string `json:"session_id"`
	OwnershipToken            string `json:"ownership_token"`
	ExpectedProviderNamespace string `json:"expected_provider_namespace"`
}
type WorkSessionReleaseResult struct {
	Version           int    `json:"version"`
	PreparationID     string `json:"preparation_id"`
	SessionID         string `json:"session_id"`
	ProviderNamespace string `json:"provider_namespace"`
	State             string `json:"state"`
}

// DispatchLifecycleBackend commits effects and evidence in the provider store.
// A provider lacking this complete port must not advertise the contract.
type DispatchLifecycleBackend interface {
	Contract(context.Context) (DispatchLifecycleContractResult, error)
	Open(context.Context, DispatchLifecycleOpenParams) (DispatchLifecycleOpenResult, error)
	Read(context.Context, DispatchLifecycleReadParams) (DispatchLifecycleReadResult, error)
	Apply(context.Context, DispatchLifecycleApplyParams) (DispatchLifecycleApplyResult, error)
	Reserve(context.Context, WorkSessionReserveParams) (WorkSessionReserveResult, error)
	Release(context.Context, WorkSessionReleaseParams) (WorkSessionReleaseResult, error)
}
