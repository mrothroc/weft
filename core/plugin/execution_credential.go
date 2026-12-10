package plugin

import (
	"encoding/json"
	"strings"
	"time"
	"unicode"
	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/core/plugin/transport"

	"wefthq.dev/weft/core/timefmt"
)

const (
	ExecutionCredentialCapability = "storage:execution-credential-v1"
	ExecutionCredentialMethod     = "execution_credential_v1"
	TaskTokenEnvKey               = "WEFT_TASK_TOKEN"
)

// CredentialEnvKeys returns a private copy of the declaration-gated credential
// inventory. Worker registration credentials have a separate trust boundary.
func CredentialEnvKeys() []string {
	return []string{"WEFT_API_TOKEN", "WEFT_AUTH_TOKEN", "WEFT_REFRESH_TOKEN", "WEFT_API_KEY", "WEFT_TENANT_ID", TaskTokenEnvKey}
}

// ValidateTaskToken checks transport-safe opaque text, never token authority.
// source identifies the boundary, not the credential value.
func ValidateTaskToken(token, source string) error {
	return transport.ValidateTaskToken(token, source)
}

type ExecutionCredentialRequest struct {
	Version    int    `json:"version"`
	ScopeID    string `json:"scope_id"`
	SubjectID  string `json:"subject_id"`
	TTLSeconds int64  `json:"ttl_seconds"`
}

// ExecutionCredentialResponse is memory-only. Only the explicit wire encoder
// includes Token; callers must never log the response or persist it as state.
type ExecutionCredentialResponse struct {
	Version   int       `json:"version"`
	ScopeID   string    `json:"scope_id"`
	SubjectID string    `json:"subject_id"`
	ExpiresAt time.Time `json:"expires_at"`
	Token     string    `json:"-"`
}

type executionCredentialWire struct {
	Version   int    `json:"version"`
	ScopeID   string `json:"scope_id"`
	SubjectID string `json:"subject_id"`
	ExpiresAt string `json:"expires_at"`
	Token     string `json:"token"`
}

func credentialError(response bool) error {
	message := "invalid execution credential request"
	if response {
		message = "invalid execution credential response"
	}
	return &ProtocolError{Code: "INVALID_PARAMS", Message: message}
}

func validCredentialID(id string) bool {
	return strings.TrimSpace(id) != "" && !strings.ContainsFunc(id, unicode.IsControl)
}

func (r ExecutionCredentialRequest) validate() error {
	if r.Version != 1 || !validCredentialID(r.ScopeID) || !validCredentialID(r.SubjectID) || r.TTLSeconds <= 0 {
		return credentialError(false)
	}
	return nil
}

// strictCredentialJSON deliberately discards parser diagnostics, which may
// contain secret-bearing input. Required zero/null fields fail validation.
func strictCredentialJSON(raw []byte, out any) error {
	if err := jsonstrict.Decode(raw, out); err != nil {
		return &ProtocolError{Code: "INVALID_PARAMS", Message: "strict-json-v1 upgrade required for execution credentials", Details: map[string]any{"error_kind": "strict_json_upgrade_required", "rule": err.(*jsonstrict.Error).Rule}}
	}

	return nil
}

func EncodeExecutionCredentialRequest(r ExecutionCredentialRequest) ([]byte, error) {
	if err := r.validate(); err != nil {
		return nil, err
	}
	return json.Marshal(r)
}
func DecodeExecutionCredentialRequest(raw []byte) (ExecutionCredentialRequest, error) {
	var r ExecutionCredentialRequest
	if err := strictCredentialJSON(raw, &r); err != nil {
		return r, err
	}
	return r, r.validate()
}

func (r ExecutionCredentialResponse) validate(req ExecutionCredentialRequest, now time.Time) error {
	if req.validate() != nil || r.Version != 1 || r.ScopeID != req.ScopeID || r.SubjectID != req.SubjectID || !r.ExpiresAt.After(now) || r.ExpiresAt.Location() != time.UTC {
		return credentialError(true)
	}
	return ValidateTaskToken(r.Token, "issuance_response")
}
func EncodeExecutionCredentialResponse(r ExecutionCredentialResponse, req ExecutionCredentialRequest, now time.Time) ([]byte, error) {
	if err := r.validate(req, now); err != nil {
		return nil, err
	}
	return json.Marshal(executionCredentialWire{r.Version, r.ScopeID, r.SubjectID, timefmt.Format(r.ExpiresAt), r.Token})
}
func DecodeExecutionCredentialResponse(raw []byte, req ExecutionCredentialRequest, now time.Time) (ExecutionCredentialResponse, error) {
	var w executionCredentialWire
	if err := strictCredentialJSON(raw, &w); err != nil {
		return ExecutionCredentialResponse{}, err
	}
	expiry, err := time.Parse(time.RFC3339, w.ExpiresAt)
	if err != nil || !strings.HasSuffix(w.ExpiresAt, "Z") {
		return ExecutionCredentialResponse{}, credentialError(true)
	}
	r := ExecutionCredentialResponse{w.Version, w.ScopeID, w.SubjectID, expiry, w.Token}
	if err := r.validate(req, now); err != nil {
		return ExecutionCredentialResponse{}, err
	}
	return r, nil
}
