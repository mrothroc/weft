package daemonproto

import (
	"time"

	"encoding/json"
	"wefthq.dev/weft/core/executor"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	coreresult "wefthq.dev/weft/core/result"
	"wefthq.dev/weft/core/worker"
	workercred "wefthq.dev/weft/internal/worker"
)

// Worker protocol method names (lease-token keyed). Served by the plugin's
// bridge_daemon_worker.go handlers; driven by the host's pluginWorkerBackend.
const (
	MethodWorkerRegister             = "worker_register"
	MethodWorkerMintCredential       = "worker_mint_credential"
	MethodWorkerRevokeCredential     = "worker_revoke_credential"
	MethodWorkerList                 = "worker_list"
	MethodWorkerHeartbeat            = "worker_heartbeat"
	MethodWorkerAck                  = "worker_ack"
	MethodWorkerProgress             = "worker_progress"
	MethodWorkerOutput               = "worker_output"
	MethodWorkerGateEvaluation       = "worker_gate_evaluation"
	MethodWorkerRefresh              = "worker_refresh"
	MethodWorkerRefreshStored        = "worker_refresh_stored"
	MethodWorkerDeriveRootCredential = "worker_derive_root_credential"
)

// WorkerRegisterParams is the worker_register request. ScopeID carries the
// selected operator scope so the provider registers the worker under the same
// scope that worker_mint_credential later mints. It is omitempty for a
// strict-decode rollout: a receiver must accept its absence, and an old
// provider that ignores it keeps its existing registration semantics.
type WorkerRegisterParams struct {
	Identity worker.WorkerIdentity `json:"identity"`
	ScopeID  string                `json:"scope_id,omitempty"`
}

// WorkerMintCredentialParams is the worker_mint_credential request.
type WorkerMintCredentialParams struct {
	WorkerID string `json:"worker_id"`
	ScopeID  string `json:"scope_id,omitempty"`
}

// WorkerMintCredentialResult is the worker_mint_credential response.
type WorkerMintCredentialResult struct {
	Credential workercred.Credential `json:"credential"`
}

func (r *WorkerMintCredentialResult) UnmarshalJSON(data []byte) error {
	credential, err := decodeCredentialResult(data)
	if err != nil {
		return err
	}
	r.Credential = credential
	return nil
}

// WorkerRevokeCredentialParams is the worker_revoke_credential request.
type WorkerRevokeCredentialParams struct {
	WorkerID string `json:"worker_id"`
}

type WorkerListParams struct {
	IncludeProcessRecovery bool `json:"include_process_recovery,omitempty"`
	IncludeProcessDrains   bool `json:"include_process_drains,omitempty"`
}

// WorkerListItem is a worker_list response entry. For a plain fleet listing,
// the optional Status classifies provider reachability as reachable, stale,
// absent, or unknown at the listing snapshot. The host does not infer that
// classification from LastSeen, which retains its provider-defined meaning.
type WorkerListItem struct {
	ProcessDrainMode string                            `json:"process_drain_mode,omitempty"`
	ProcessDrains    []public.WorkerProcessDrainStatus `json:"process_drains,omitempty"`
	WorkerID         string                            `json:"worker_id"`
	ScopeID          string                            `json:"scope_id,omitempty"`
	LastSeen         *time.Time                        `json:"last_seen,omitempty"`
	Revoked          bool                              `json:"revoked,omitempty"`
	Labels           map[string]string                 `json:"labels,omitempty"`
	Status           string                            `json:"status,omitempty"`
	Source           string                            `json:"source,omitempty"`
}

// WorkerListResult is the worker_list response.
type WorkerListResult struct {
	ObservedAt *time.Time       `json:"observed_at,omitempty"`
	Workers    []WorkerListItem `json:"workers"`
}

// LeaseTokenParams is the request shape for the lease-token-keyed methods
// that carry only the token (worker_ack).
type LeaseTokenParams struct {
	public.WorkerExecutionBinding
	LeaseToken string `json:"lease_token"`
}

// WorkerProgressParams is the worker_progress request.
type WorkerProgressParams struct {
	public.WorkerExecutionBinding
	LeaseToken string `json:"lease_token"`
	Percentage int    `json:"percentage"`
	Message    string `json:"message"`
}

// WorkerOutputParams is the worker_output request.
type WorkerOutputParams struct {
	public.WorkerExecutionBinding
	LeaseToken string `json:"lease_token"`
	Output     string `json:"output"`
}

// WorkerGateEvaluationParams is the worker_gate_evaluation request.
type WorkerGateEvaluationParams struct {
	public.WorkerExecutionBinding
	Record executor.GateEvaluationRecord `json:"record"`
}

// Validate enforces strict acknowledgement semantics for the shared gate audit
// record at the worker daemonproto boundary.
func (p WorkerGateEvaluationParams) Validate() error {
	return coreresult.ValidateDisputeAcknowledgements(p.Record.DisputeAcknowledgements)
}

// WorkerRefreshParams is the worker_refresh request. The daemon plugin reads
// its current worker credential from WEFT_WORKER_CREDENTIAL and returns the
// rotated credential in WorkerRefreshResult.
type WorkerRefreshParams struct{}

// WorkerRefreshResult is the worker_refresh response.
type WorkerRefreshResult struct {
	Credential workercred.Credential `json:"credential"`
}

func (r *WorkerRefreshResult) UnmarshalJSON(data []byte) error {
	credential, err := decodeCredentialResult(data)
	if err != nil {
		return err
	}
	r.Credential = credential
	return nil
}

// WorkerRefreshStoredParams is the worker_refresh_stored request. Unlike
// worker_refresh (which self-rotates the plugin's HELD credential read from
// WEFT_WORKER_CREDENTIAL), this operator op passes the STORED credential to
// refresh explicitly: the daemon plugin POSTs the no-auth body refresh for the
// given worker_id/refresh_token/scope_id and returns the rotated credential
// WITHOUT mutating its held runtime credential. Backs `weft worker refresh
// WORKER_ID`.
type WorkerRefreshStoredParams struct {
	WorkerID     string `json:"worker_id"`
	RefreshToken string `json:"refresh_token"`
	ScopeID      string `json:"scope_id,omitempty"`
}

// WorkerRefreshStoredResult is the worker_refresh_stored response.
type WorkerRefreshStoredResult struct {
	Credential workercred.Credential `json:"credential"`
}

func (r *WorkerRefreshStoredResult) UnmarshalJSON(data []byte) error {
	credential, err := decodeCredentialResult(data)
	if err != nil {
		return err
	}
	r.Credential = credential
	return nil
}

// WorkerDeriveRootCredentialParams is the worker_derive_root_credential
// request shape for plugins that expose root-scoped credential derivation over
// the daemon component.
type WorkerDeriveRootCredentialParams struct {
	ProjectRoot string `json:"project_root"`
}

// WorkerDeriveRootCredentialResult is the worker_derive_root_credential
// response. The host verifies RootFingerprint against its own project_root
// fingerprint calculation before persisting or forwarding the credential.
type WorkerDeriveRootCredentialResult struct {
	Credential      workercred.Credential `json:"credential"`
	WorkerID        string                `json:"worker_id"`
	RootFingerprint string                `json:"root_fingerprint"`
	ParentWorkerID  string                `json:"parent_worker_id"`
}

func (r *WorkerDeriveRootCredentialResult) UnmarshalJSON(data []byte) error {
	var wire struct {
		Credential      json.RawMessage `json:"credential"`
		WorkerID        string          `json:"worker_id"`
		RootFingerprint string          `json:"root_fingerprint"`
		ParentWorkerID  string          `json:"parent_worker_id"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	credential, err := decodeWorkerCredentialWire(wire.Credential)
	if err != nil {
		return err
	}
	r.Credential = credential
	r.WorkerID = wire.WorkerID
	r.RootFingerprint = wire.RootFingerprint
	r.ParentWorkerID = wire.ParentWorkerID
	return nil
}

func decodeCredentialResult(data []byte) (workercred.Credential, error) {
	var wire struct {
		Credential json.RawMessage `json:"credential"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return workercred.Credential{}, err
	}
	return decodeWorkerCredentialWire(wire.Credential)
}

func decodeWorkerCredentialWire(data json.RawMessage) (workercred.Credential, error) {
	if len(data) == 0 || string(data) == "null" {
		return workercred.Credential{}, nil
	}
	var wire struct {
		AccessToken          string            `json:"access_token"`
		AccessTokenExpiry    time.Time         `json:"access_token_expiry"`
		AccessTokenExpiresIn int64             `json:"access_token_expires_in"`
		RefreshToken         string            `json:"refresh_token"`
		WorkerID             string            `json:"worker_id"`
		ScopeID              string            `json:"scope_id"`
		Attributes           map[string]string `json:"attributes,omitempty"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return workercred.Credential{}, err
	}
	credential := workercred.Credential{
		AccessToken:       wire.AccessToken,
		AccessTokenExpiry: wire.AccessTokenExpiry,
		RefreshToken:      wire.RefreshToken,
		WorkerID:          wire.WorkerID,
		Attributes:        wire.Attributes,
	}
	if credential.AccessTokenExpiry.IsZero() && wire.AccessTokenExpiresIn > 0 {
		credential.AccessTokenExpiry = time.Now().Add(time.Duration(wire.AccessTokenExpiresIn) * time.Second)
	}
	if wire.ScopeID != "" && credential.GetScope() == "" {
		credential.SetScope(wire.ScopeID)
	}
	return credential, nil
}
