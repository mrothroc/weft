package daemonproto

import (
	"context"
	"time"
)

const (
	DispatchSettlementVersion        = 1
	DispatchSettlementContract       = "dispatch-escalation-settlement-v1"
	MethodDispatchSettlementContract = "dispatch_settlement_contract"
	MethodDispatchSettlementRead     = "dispatch_settlement_read"
	MethodDispatchSettlementApply    = "dispatch_settlement_apply"
	MethodEscalationListPending      = "escalation_list_pending"
)

func DispatchSettlementMethods() []string {
	return []string{MethodDispatchSettlementRead, MethodDispatchSettlementApply, MethodEscalationListPending}
}

type DispatchSettlementContractResult struct {
	Version           int      `json:"version"`
	Contract          string   `json:"contract"`
	ProviderNamespace string   `json:"provider_namespace"`
	LifecycleContract string   `json:"lifecycle_contract"`
	Atomicity         string   `json:"atomicity"`
	Claim             string   `json:"claim"`
	Retention         string   `json:"retention"`
	Methods           []string `json:"methods"`
}

type DispatchPendingEscalation struct {
	ID             string            `json:"id"`
	TaskID         string            `json:"task_id"`
	Revision       string            `json:"revision"`
	Question       string            `json:"question"`
	Options        []string          `json:"options"`
	Metadata       map[string]string `json:"metadata"`
	CreatedAt      time.Time         `json:"created_at"`
	ExecutorName   string            `json:"executor_name"`
	ContextSummary string            `json:"context_summary"`
	WorktreePath   string            `json:"worktree_path"`
}

type DispatchSettlementPendingParams struct {
	Version                   int    `json:"version"`
	ExpectedProviderNamespace string `json:"expected_provider_namespace"`
	RepoRoot                  string `json:"repo_root"`
	TaskID                    string `json:"task_id"`
}
type DispatchSettlementPendingResult struct {
	Version           int                         `json:"version"`
	ProviderNamespace string                      `json:"provider_namespace"`
	RepoRoot          string                      `json:"repo_root"`
	TaskID            string                      `json:"task_id"`
	Escalations       []DispatchPendingEscalation `json:"escalations"`
}

type DispatchSettlementCommand struct {
	Kind                    string `json:"kind"`
	EscalationRevision      string `json:"escalation_revision"`
	Answer                  string `json:"answer"`
	Actor                   string `json:"actor"`
	AcceptanceEffectID      string `json:"acceptance_effect_id"`
	AcceptanceCommandDigest string `json:"acceptance_command_digest"`
}
type DispatchSettlementResolution struct {
	EscalationID     string    `json:"escalation_id"`
	TaskID           string    `json:"task_id"`
	PreviousRevision string    `json:"previous_revision"`
	Revision         string    `json:"revision"`
	Answer           string    `json:"answer"`
	ResolvedBy       string    `json:"resolved_by"`
	ResolvedAt       time.Time `json:"resolved_at"`
}
type DispatchSettlementReceipt struct {
	Version           int                          `json:"version"`
	Binding           DispatchLifecycleBinding     `json:"binding"`
	EffectID          string                       `json:"effect_id"`
	Kind              string                       `json:"kind"`
	CommandDigest     string                       `json:"command_digest"`
	AppliedGeneration string                       `json:"applied_generation"`
	Result            string                       `json:"result"`
	AcknowledgedAt    time.Time                    `json:"acknowledged_at"`
	Command           DispatchSettlementCommand    `json:"command"`
	Resolution        DispatchSettlementResolution `json:"resolution"`
}
type DispatchSettlementApplyParams struct {
	Version                   int                       `json:"version"`
	Binding                   DispatchLifecycleBinding  `json:"binding"`
	Handle                    DispatchLifecycleHandle   `json:"handle"`
	ExpectedProviderNamespace string                    `json:"expected_provider_namespace"`
	EffectID                  string                    `json:"effect_id"`
	CommandDigest             string                    `json:"command_digest"`
	Command                   DispatchSettlementCommand `json:"command"`
}
type DispatchSettlementApplyResult struct {
	Version           int                       `json:"version"`
	Binding           DispatchLifecycleBinding  `json:"binding"`
	Handle            DispatchLifecycleHandle   `json:"handle"`
	ProviderNamespace string                    `json:"provider_namespace"`
	Receipt           DispatchSettlementReceipt `json:"receipt"`
}
type DispatchSettlementReadResult struct {
	Version   int                         `json:"version"`
	Lifecycle DispatchLifecycleReadResult `json:"lifecycle"`
	Receipts  []DispatchSettlementReceipt `json:"receipts"`
}

// DispatchSettlementBackend atomically resolves an exclusively reserved pending
// decision with its immutable receipt in the provider's native transaction.
// Contract and Read reuse the existing v1 request envelopes without aliases.
type DispatchSettlementBackend interface {
	Contract(context.Context) (DispatchSettlementContractResult, error)
	ListPending(context.Context, DispatchSettlementPendingParams) (DispatchSettlementPendingResult, error)
	Read(context.Context, DispatchLifecycleReadParams) (DispatchSettlementReadResult, error)
	Apply(context.Context, DispatchSettlementApplyParams) (DispatchSettlementApplyResult, error)
}
