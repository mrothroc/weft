package daemonproto

import (
	"crypto/ed25519"
	"encoding/json"
	"time"

	"wefthq.dev/weft/core/executor"
)

const AdhocReferenceVersion = 1
const AdhocEffectVersion = 2

// RefusalKindArtifactOutputRewrite marks a definitive verdict refusal that
// permits a fresh output from the independent stage.
const RefusalKindArtifactOutputRewrite = "artifact_output_rewrite"

const AdhocReferenceDomain = "weft/adhoc-effect-reference/v1"
const AdhocCancelDomain = "weft/adhoc-effect-cancel/v1"

// AdhocRunBinding is acquisition correlation without a lease bearer.
type AdhocRunBinding struct {
	RunID            string    `json:"run_id"`
	Attempt          uint64    `json:"attempt"`
	DispatchedAt     time.Time `json:"dispatched_at"`
	Placement        string    `json:"placement"`
	PredecessorRunID string    `json:"predecessor_run_id"`
}

type AdhocEffectScope struct {
	Audience          string `json:"audience"`
	ProviderNamespace string `json:"provider_namespace"`
	StoreID           string `json:"store_id"`
	ProviderPartition string `json:"provider_partition"`
	TaskRef           string `json:"task_ref"`
	TaskLifetime      string `json:"task_lifetime"`
	TaskGeneration    string `json:"task_generation"`
	SourceRoot        string `json:"source_root"`
}

// AdhocStageWitness carries host-verified facts, never a session locator.
type AdhocStageWitness struct {
	Adapter                   string `json:"adapter,omitempty"`
	AnchorEngine              string `json:"anchor_engine,omitempty"`
	LaunchNonce               string `json:"launch_nonce,omitempty"`
	Version                   int    `json:"version"`
	ProofKind                 string `json:"proof_kind"`
	RunStateRevision          uint64 `json:"run_state_revision"`
	ScopeID                   string `json:"scope_id"`
	StoreID                   string `json:"store_id"`
	TaskRef                   string `json:"task_ref"`
	RunID                     string `json:"run_id"`
	Attempt                   uint64 `json:"attempt"`
	LeaseGeneration           string `json:"lease_generation"`
	LeaseFingerprint          string `json:"lease_fingerprint"`
	ExecutionID               string `json:"execution_id"`
	ParentActor               string `json:"parent_actor"`
	ActingActor               string `json:"acting_actor"`
	WorkflowDigest            string `json:"workflow_digest"`
	Stage                     string `json:"stage"`
	Visit                     uint64 `json:"visit"`
	VisitCount                uint64 `json:"visit_count"`
	VisitStatus               string `json:"visit_status"`
	VisitMode                 string `json:"visit_mode"`
	Anchor                    string `json:"anchor"`
	IndependentOf             string `json:"independent_of"`
	ArtifactDeclarationDigest string `json:"artifact_declaration_digest"`
	AnchorPrincipal           string `json:"anchor_principal"`
	AnchorPresent             bool   `json:"anchor_present"`
	SessionPresent            bool   `json:"session_present"`
	SessionPrincipal          string `json:"session_principal"`
	SelectedEngine            string `json:"selected_engine"`
	SessionEngine             string `json:"session_engine"`
	SessionDistinctFromAnchor bool   `json:"session_distinct_from_anchor"`
}

type AdhocCorrelation struct {
	Run              AdhocRunBinding `json:"run"`
	ExecutionID      string          `json:"execution_id"`
	LeaseFingerprint string          `json:"lease_fingerprint"`
	LeaseGeneration  string          `json:"lease_generation"`
	BindingID        string          `json:"binding_id"`
	ReservationID    string          `json:"reservation_id"`
	ActorID          string          `json:"actor_id"`
	OperationID      string          `json:"operation_id"`
	Kind             string          `json:"kind"`
}

type AdhocReceiptBinding struct {
	AdhocCorrelation
	BindingPhase    string `json:"binding_phase"`
	BindingRevision uint64 `json:"binding_revision"`
}

type AdhocEffectBinding struct {
	AdhocReceiptBinding
	Mode    string             `json:"mode"`
	DrainID string             `json:"drain_id"`
	Stage   *AdhocStageWitness `json:"stage,omitempty"`
}

type AdhocEffectOperation struct {
	Version int              `json:"version"`
	Scope   AdhocEffectScope `json:"scope"`
	AdhocEffectBinding
	Command json.RawMessage `json:"command"`
}

type AdhocEffectClaims struct {
	Version     int    `json:"version"`
	IssuerID    string `json:"issuer_id"`
	IssuerEpoch string `json:"issuer_epoch"`
	KeyID       string `json:"key_id"`
	ReferenceID string `json:"reference_id"`
	AdhocEffectScope
	AdhocEffectBinding
	RequestDigest string    `json:"request_digest"`
	IssuedAt      time.Time `json:"issued_at"`
	NotBefore     time.Time `json:"not_before"`
	AdmitUntil    time.Time `json:"admit_until"`
}

type AdhocEffectReference struct {
	Claims    AdhocEffectClaims `json:"claims"`
	Signature string            `json:"signature"`
}

type AdhocEffectParams struct {
	Operation AdhocEffectOperation `json:"operation"`
	Reference AdhocEffectReference `json:"reference"`
}

// AdhocVerificationKey must arrive through an independently trusted attachment.
// A public key carried in a request never establishes issuer trust.
type AdhocVerificationKey struct {
	IssuerID    string            `json:"issuer_id"`
	IssuerEpoch string            `json:"issuer_epoch"`
	Audience    string            `json:"audience"`
	PublicKey   ed25519.PublicKey `json:"public_key"`
	HistoryOnly bool              `json:"history_only"`
}

type AdhocEffectTrust struct {
	Scope AdhocEffectScope
	Keys  map[string]AdhocVerificationKey
	// Optional acquisition context supplied by the provider's own guard.
	LeaseFingerprint string
	LeaseGeneration  string
}

type AdhocEffectReceipt struct {
	ReleasedVersion       *time.Time        `json:"released_version,omitempty"`
	Implementation        *ClaimAssessment  `json:"implementation,omitempty"`
	Crash                 *StageCrash       `json:"stage_crash,omitempty"`
	RecoverFailure        string            `json:"recover_failure,omitempty"`
	Fix                   *FixAck           `json:"fix_ack,omitempty"`
	ClaimResult           *AdhocClaimResult `json:"claim_result,omitempty"`
	Version               int               `json:"version"`
	IssuerID              string            `json:"issuer_id"`
	IssuerEpoch           string            `json:"issuer_epoch"`
	ReferenceID           string            `json:"reference_id"`
	ReferenceClaimsDigest string            `json:"reference_claims_digest"`
	RequestDigest         string            `json:"request_digest"`
	Scope                 AdhocEffectScope  `json:"scope"`
	AdhocReceiptBinding
	Phase          string                    `json:"phase"`
	Refusal        string                    `json:"refusal"`
	RefusalKind    string                    `json:"refusal_kind,omitempty"`
	ArtifactReason string                    `json:"artifact_reason,omitempty"`
	Artifact       *executor.ArtifactAck     `json:"artifact,omitempty"`
	Event          *executor.EscalationEvent `json:"event,omitempty"`
}

type AdhocEffectResult struct {
	Version    int                `json:"version"`
	Historical bool               `json:"historical"`
	Receipt    AdhocEffectReceipt `json:"receipt"`
}

type AdhocCancelClaims struct {
	Version               int       `json:"version"`
	Action                string    `json:"action"`
	IssuerID              string    `json:"issuer_id"`
	IssuerEpoch           string    `json:"issuer_epoch"`
	KeyID                 string    `json:"key_id"`
	Audience              string    `json:"audience"`
	ProviderNamespace     string    `json:"provider_namespace"`
	StoreID               string    `json:"store_id"`
	ProviderPartition     string    `json:"provider_partition"`
	ReferenceID           string    `json:"reference_id"`
	ReferenceClaimsDigest string    `json:"reference_claims_digest"`
	OperationID           string    `json:"operation_id"`
	RequestDigest         string    `json:"request_digest"`
	CancellationID        string    `json:"cancellation_id"`
	IssuedAt              time.Time `json:"issued_at"`
	NotBefore             time.Time `json:"not_before"`
	AdmitUntil            time.Time `json:"admit_until"`
}

type AdhocCancelParams struct {
	Claims    AdhocCancelClaims    `json:"claims"`
	Signature string               `json:"signature"`
	Reference AdhocEffectReference `json:"reference"`
}

type AdhocCancellationTombstone struct {
	Version               int              `json:"version"`
	IssuerID              string           `json:"issuer_id"`
	IssuerEpoch           string           `json:"issuer_epoch"`
	ReferenceID           string           `json:"reference_id"`
	ReferenceClaimsDigest string           `json:"reference_claims_digest"`
	RequestDigest         string           `json:"request_digest"`
	Scope                 AdhocEffectScope `json:"scope"`
	AdhocCorrelation
	CancellationID string    `json:"cancellation_id"`
	CancelledAt    time.Time `json:"cancelled_at"`
}

// The explicit outcome closes the receipt union; never compensate acceptance.
type AdhocCancelReceipt struct {
	Version               int             `json:"version"`
	IssuerID              string          `json:"issuer_id"`
	ReferenceID           string          `json:"reference_id"`
	ReferenceClaimsDigest string          `json:"reference_claims_digest"`
	OperationID           string          `json:"operation_id"`
	RequestDigest         string          `json:"request_digest"`
	CancellationID        string          `json:"cancellation_id"`
	Outcome               string          `json:"outcome"`
	Receipt               json.RawMessage `json:"receipt"`
}

type AdhocCancelResult struct {
	Version    int                `json:"version"`
	Historical bool               `json:"historical"`
	Receipt    AdhocCancelReceipt `json:"receipt"`
}
