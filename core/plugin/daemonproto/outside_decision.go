package daemonproto

import (
	"context"
	"encoding/json"
	"time"
	"wefthq.dev/weft/core/executor"
)

// This contract is opt-in. Declarations do not advertise or activate handlers.
const (
	OutsideDecisionVersion                  = 1
	OutsideDecisionContract                 = "outside-decision-context-v1"
	OutsideDecisionCoherence                = "coherent-entity-decision-v1"
	OutsideDecisionReservation              = "context-fenced-reservation-v1"
	OutsideDecisionPublication              = "publication-receipts-v1"
	OutsideDecisionOutcomeAuthorization     = "owner-serialized-outcome-v1"
	OutsideDecisionContextRevision          = "outside_decision_context_revision"
	MethodOutsideDecisionContract           = "outside_decision_contract"
	MethodOutsideDecisionContext            = "outside_decision_context"
	MethodOutsideDecisionInventory          = "outside_decision_inventory"
	MethodOutsideDecisionPublish            = "outside_decision_publish"
	MethodOutsideDecisionPublicationRead    = "outside_decision_publication_read"
	MethodOutsideDecisionSelectionAuthorize = "outside_decision_selection_authorize"
	MethodOutsideDecisionSelectionRead      = "outside_decision_selection_read"
)

func OutsideDecisionMethods() []string {
	return []string{MethodOutsideDecisionContract, MethodOutsideDecisionContext, MethodOutsideDecisionInventory, MethodOutsideDecisionPublish, MethodOutsideDecisionPublicationRead, MethodOutsideDecisionSelectionAuthorize, MethodOutsideDecisionSelectionRead}
}

// OutsideDecisionAdmissionIdentity is the stable (namespace, root, provider key, run) tuple.
// Scheduler admission lookup names remain provisional until that public contract lands.
// Attempt/generation are separate live fences; origin history is never authority.
type OutsideDecisionAdmissionIdentity struct {
	ProviderNamespace    string `json:"provider_namespace"`
	RepoRoot             string `json:"repo_root"`
	ProviderAdmissionKey string `json:"provider_admission_key"`
	RunID                string `json:"run_id"`
}

type OutsideDecisionWorkerSource struct {
	Kind                 string                           `json:"kind"`
	Admission            OutsideDecisionAdmissionIdentity `json:"admission"`
	EntityRef            string                           `json:"entity_ref"`
	Attempt              uint64                           `json:"attempt"`
	ExecutionID          string                           `json:"execution_id"`
	LeaseGeneration      string                           `json:"lease_generation"`
	LeaseReferenceDigest string                           `json:"lease_reference_digest"`
}

type OutsideDecisionAdhocSource struct {
	Kind                 string `json:"kind"`
	ProviderNamespace    string `json:"provider_namespace"`
	EntityRef            string `json:"entity_ref"`
	RunID                string `json:"run_id"`
	Attempt              uint64 `json:"attempt"`
	ExecutionID          string `json:"execution_id"`
	LeaseGeneration      string `json:"lease_generation"`
	LeaseReferenceDigest string `json:"lease_reference_digest"`
}

// OutsideDecisionSource is a flat closed tagged union. Admission belongs only
// to worker; ProviderNamespace/RunID belong only to ad hoc. Variant decoders
// require exactly the selected fields, including empty entity correlation.
type OutsideDecisionSource struct {
	Kind                 string                            `json:"kind"`
	Admission            *OutsideDecisionAdmissionIdentity `json:"admission,omitempty"`
	ProviderNamespace    string                            `json:"provider_namespace,omitempty"`
	RunID                string                            `json:"run_id,omitempty"`
	EntityRef            string                            `json:"entity_ref"`
	Attempt              uint64                            `json:"attempt"`
	ExecutionID          string                            `json:"execution_id"`
	LeaseGeneration      string                            `json:"lease_generation"`
	LeaseReferenceDigest string                            `json:"lease_reference_digest"`
}

type OutsideDecisionWorkerAuthority struct {
	Source      OutsideDecisionWorkerSource `json:"source"`
	Run         executor.RunBinding         `json:"run"`
	ExecutionID string                      `json:"execution_id"`
	Lease       executor.LeaseRef           `json:"lease"`
	LeaseToken  string                      `json:"lease_token"`
}

type OutsideDecisionAdhocAuthority struct {
	Source OutsideDecisionAdhocSource `json:"source"`
	Effect AdhocEffectParams          `json:"effect"`
}

// OutsideDecisionAuthority is private protocol data: never log it or its bearer.
// Shape validation is not authentication, historical-read authorization or a live grant check.
type OutsideDecisionAuthority struct {
	Kind   string                          `json:"kind"`
	Worker *OutsideDecisionWorkerAuthority `json:"worker,omitempty"`
	Adhoc  *OutsideDecisionAdhocAuthority  `json:"adhoc,omitempty"`
}

type OutsideDecisionHistoryReader struct {
	Source    OutsideDecisionSource `json:"source"`
	ReceiptID string                `json:"receipt_id"`
}

type OutsideDecisionContractParams struct {
	Version int `json:"version"`
}

type OutsideDecisionContractResult struct {
	Version              int      `json:"version"`
	Contract             string   `json:"contract"`
	ProviderNamespace    string   `json:"provider_namespace"`
	LifecycleContract    string   `json:"lifecycle_contract"`
	SettlementContract   string   `json:"settlement_contract"`
	Coherence            string   `json:"coherence"`
	Reservation          string   `json:"reservation"`
	Publication          string   `json:"publication"`
	OutcomeAuthorization string   `json:"outcome_authorization"`
	Methods              []string `json:"methods"`
}

type OutsideDecisionContextParams struct {
	Version                   int    `json:"version"`
	ExpectedProviderNamespace string `json:"expected_provider_namespace"`
	RepoRoot                  string `json:"repo_root"`
	EntityRef                 string `json:"entity_ref"`
	DecisionID                string `json:"decision_id"`
}

type OutsideDecisionEntity struct {
	ID         string                     `json:"id"`
	Status     string                     `json:"status"`
	Revision   string                     `json:"revision"`
	Attributes map[string]json.RawMessage `json:"attributes"`
}

type OutsideDecisionView struct {
	ID               string            `json:"id"`
	EntityRef        string            `json:"entity_ref"`
	Revision         string            `json:"revision"`
	Origin           string            `json:"origin"`
	OutcomeID        string            `json:"outcome_id"`
	Question         string            `json:"question"`
	Options          []string          `json:"options"`
	Metadata         map[string]string `json:"metadata"`
	CreatedAt        time.Time         `json:"created_at"`
	ResolvedAt       *time.Time        `json:"resolved_at"`
	Answer           string            `json:"answer"`
	ResolvedBy       string            `json:"resolved_by"`
	ExecutorName     string            `json:"executor_name"`
	ContextSummary   string            `json:"context_summary"`
	WorktreePath     string            `json:"worktree_path"`
	ConsumptionState string            `json:"consumption_state"`
}

type OutsideDecisionContextResult struct {
	Version            int                   `json:"version"`
	ProviderNamespace  string                `json:"provider_namespace"`
	RepoRoot           string                `json:"repo_root"`
	EntityRef          string                `json:"entity_ref"`
	EntityFound        bool                  `json:"entity_found"`
	Entity             OutsideDecisionEntity `json:"entity"`
	ContextRevision    string                `json:"context_revision"`
	RedispatchEligible bool                  `json:"redispatch_eligible"`
	RefusalReason      string                `json:"refusal_reason"`
	Decisions          []OutsideDecisionView `json:"decisions"`
}

type OutsideDecisionInventoryParams struct {
	Version                   int    `json:"version"`
	ExpectedProviderNamespace string `json:"expected_provider_namespace"`
	RepoRoot                  string `json:"repo_root"`
	EntityRef                 string `json:"entity_ref"`
	Filter                    string `json:"filter"`
	Cursor                    string `json:"cursor"`
	Limit                     int    `json:"limit"`
}

type OutsideDecisionInventoryResult struct {
	Version           int                   `json:"version"`
	ProviderNamespace string                `json:"provider_namespace"`
	RepoRoot          string                `json:"repo_root"`
	EntityRef         string                `json:"entity_ref"`
	Items             []OutsideDecisionView `json:"items"`
	NextCursor        string                `json:"next_cursor"`
	PendingCount      uint64                `json:"pending_count"`
	SnapshotRevision  string                `json:"snapshot_revision"`
}

type OutsideDecisionPublishParams struct {
	Version                   int                      `json:"version"`
	ExpectedProviderNamespace string                   `json:"expected_provider_namespace"`
	Authority                 OutsideDecisionAuthority `json:"authority"`
	OutcomeID                 string                   `json:"outcome_id"`
	SelectedEventID           string                   `json:"selected_event_id"`
	RequestDigest             string                   `json:"request_digest"`
	Payload                   json.RawMessage          `json:"payload"`
}

type OutsideDecisionPublicationReceipt struct {
	Version             int       `json:"version"`
	ReceiptID           string    `json:"receipt_id"`
	ProviderNamespace   string    `json:"provider_namespace"`
	OutcomeID           string    `json:"outcome_id"`
	SelectedEventID     string    `json:"selected_event_id"`
	EntityRef           string    `json:"entity_ref"`
	DecisionID          string    `json:"decision_id"`
	DecisionRevision    string    `json:"decision_revision"`
	RequestDigest       string    `json:"request_digest"`
	AcknowledgedAt      time.Time `json:"acknowledged_at"`
	SourceBindingDigest string    `json:"source_binding_digest"`
}

type OutsideDecisionPublishResult struct {
	Version           int                               `json:"version"`
	ProviderNamespace string                            `json:"provider_namespace"`
	Receipt           OutsideDecisionPublicationReceipt `json:"receipt"`
}

type OutsideDecisionPublicationReadParams struct {
	Version                   int                          `json:"version"`
	ExpectedProviderNamespace string                       `json:"expected_provider_namespace"`
	Reader                    OutsideDecisionHistoryReader `json:"reader"`
	OutcomeID                 string                       `json:"outcome_id"`
	RequestDigest             string                       `json:"request_digest"`
}

type OutsideDecisionPublicationReadResult struct {
	Version           int                                 `json:"version"`
	ProviderNamespace string                              `json:"provider_namespace"`
	Found             bool                                `json:"found"`
	Receipts          []OutsideDecisionPublicationReceipt `json:"receipts"`
}

type OutsideDecisionSelectionAuthorizeParams struct {
	Version                   int                      `json:"version"`
	ExpectedProviderNamespace string                   `json:"expected_provider_namespace"`
	Authority                 OutsideDecisionAuthority `json:"authority"`
	OutcomeID                 string                   `json:"outcome_id"`
	PublicationDigest         string                   `json:"publication_digest"`
	Event                     executor.RunEvent        `json:"event"`
	EventDigest               string                   `json:"event_digest"`
}

type OutsideDecisionSelectionReceipt struct {
	Version            int                   `json:"version"`
	ReceiptID          string                `json:"receipt_id"`
	AuthorityNamespace string                `json:"authority_namespace"`
	Source             OutsideDecisionSource `json:"source"`
	OutcomeID          string                `json:"outcome_id"`
	EventID            string                `json:"event_id"`
	Sequence           uint64                `json:"sequence"`
	EventDigest        string                `json:"event_digest"`
	PublicationDigest  string                `json:"publication_digest"`
	AuthorizedAt       time.Time             `json:"authorized_at"`
}

type OutsideDecisionSelectionAuthorizeResult struct {
	Version           int                             `json:"version"`
	ProviderNamespace string                          `json:"provider_namespace"`
	Receipt           OutsideDecisionSelectionReceipt `json:"receipt"`
}

type OutsideDecisionSelectionReadParams struct {
	Version                   int                          `json:"version"`
	ExpectedProviderNamespace string                       `json:"expected_provider_namespace"`
	Reader                    OutsideDecisionHistoryReader `json:"reader"`
	OutcomeID                 string                       `json:"outcome_id"`
	EventID                   string                       `json:"event_id"`
	EventDigest               string                       `json:"event_digest"`
}

type OutsideDecisionSelectionReadResult struct {
	Version           int                               `json:"version"`
	ProviderNamespace string                            `json:"provider_namespace"`
	Found             bool                              `json:"found"`
	Receipts          []OutsideDecisionSelectionReceipt `json:"receipts"`
}

// OutsideDecisionBackend requires native coherent reads and owner-serialized writes.
// Historical reads authenticate an independent current audit/recovery principal.
// Implementations must retain exact receipts; IDs and expired lease tokens are not credentials.
type OutsideDecisionBackend interface {
	Contract(context.Context, OutsideDecisionContractParams) (OutsideDecisionContractResult, error)
	Context(context.Context, OutsideDecisionContextParams) (OutsideDecisionContextResult, error)
	Inventory(context.Context, OutsideDecisionInventoryParams) (OutsideDecisionInventoryResult, error)
	Publish(context.Context, OutsideDecisionPublishParams) (OutsideDecisionPublishResult, error)
	PublicationRead(context.Context, OutsideDecisionPublicationReadParams) (OutsideDecisionPublicationReadResult, error)
	SelectionAuthorize(context.Context, OutsideDecisionSelectionAuthorizeParams) (OutsideDecisionSelectionAuthorizeResult, error)
	SelectionRead(context.Context, OutsideDecisionSelectionReadParams) (OutsideDecisionSelectionReadResult, error)
}
