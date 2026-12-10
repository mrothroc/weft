package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"
	"wefthq.dev/weft/internal/redaction"
)

const (
	// EnvCredentialVariable is the default environment variable used for worker credentials.
	EnvCredentialVariable = "WEFT_WORKER_CREDENTIAL"

	refreshSkew = 60 * time.Second
)

// Credential is the worker-owned authentication material used by daemon workers.
//
// Cloud-plugin-specific fields are stored in Attributes using string keys.
// The cloud adapter uses Attributes["scope_id"] to identify the credential
// scope for C2 API requests. Pre-cutover credentials may carry a top-level
// "tenant_id" JSON key or an Attributes["tenant_id"] entry; UnmarshalJSON and
// GetScope accept those on read (migration) so already-deployed workers keep
// functioning.
type Credential struct {
	AccessToken       string            `json:"access_token"`
	AccessTokenExpiry time.Time         `json:"access_token_expiry"`
	RefreshToken      string            `json:"refresh_token"`
	WorkerID          string            `json:"worker_id"`
	Attributes        map[string]string `json:"attributes,omitempty"` // plugin-owned key/value pairs (e.g. "scope_id")
}

// UnmarshalJSON implements backward-compatible JSON decoding. Pre-cutover
// credentials serialized before this rename carry a top-level "tenant_id" key.
// This decoder promotes it into Attributes["scope_id"] (migration read only,
// not a compat shim) so existing deployed workers continue to function.
func (c *Credential) UnmarshalJSON(data []byte) error {
	// Use a type alias to avoid infinite recursion.
	type raw struct {
		AccessToken       string            `json:"access_token"`
		AccessTokenExpiry time.Time         `json:"access_token_expiry"`
		RefreshToken      string            `json:"refresh_token"`
		WorkerID          string            `json:"worker_id"`
		Attributes        map[string]string `json:"attributes,omitempty"`
		// ScopeID captures a top-level scope_id (the flat env/mint credential
		// shape produced by marshalCloudWorkerCredentialEnv and C2).
		ScopeID string `json:"scope_id"`
		// LegacyTenant captures the old top-level tenant_id for migration only.
		LegacyTenant string `json:"tenant_id"`
	}
	var r raw
	if err := json.Unmarshal(data, &r); err != nil {
		return err
	}
	c.AccessToken = r.AccessToken
	c.AccessTokenExpiry = r.AccessTokenExpiry
	c.RefreshToken = r.RefreshToken
	c.WorkerID = r.WorkerID
	c.Attributes = r.Attributes
	// Promote a top-level scope_id (new) or legacy tenant_id (migration) into
	// Attributes["scope_id"] when the scope is not already set under either the
	// new or legacy attributes key.
	if promoted := r.ScopeID; promoted != "" || r.LegacyTenant != "" {
		if promoted == "" {
			promoted = r.LegacyTenant // legacy pre-cutover top-level key
		}
		if c.Attributes == nil {
			c.Attributes = make(map[string]string)
		}
		if c.Attributes["scope_id"] == "" && c.Attributes["tenant_id"] == "" {
			c.Attributes["scope_id"] = promoted
		}
	}
	return c.Admit()
}

// GetScope returns the credential scope identifier from Attributes. Returns
// empty string when no scope is set. Pre-cutover credentials that stored the
// scope under the legacy "tenant_id" attributes key are still read.
func (c Credential) GetScope() string {
	if s := c.Attributes["scope_id"]; s != "" {
		return s
	}
	return c.Attributes["tenant_id"] // legacy pre-cutover attributes
}

// SetScope sets the credential scope identifier in Attributes.
func (c *Credential) SetScope(scope string) {
	if c.Attributes == nil {
		c.Attributes = make(map[string]string)
	}
	c.Attributes["scope_id"] = scope
}

// Source loads, saves, and deletes worker credentials.
type Source interface {
	Load() (Credential, error)
	Save(Credential) error
	Delete() error
}

// RefreshFunc exchanges an expiring credential for a fresh credential.
type RefreshFunc func(context.Context, Credential) (Credential, error)

// EnvSource stores the worker credential as a JSON blob in an environment variable.
type EnvSource struct {
	EnvVar      string
	RefreshFunc RefreshFunc
	Now         func() time.Time
}

// Load reads and decodes the configured worker credential environment variable.
func (s EnvSource) Load() (Credential, error) {
	raw := os.Getenv(s.envVar())
	if raw == "" {
		return Credential{}, fmt.Errorf("%s is not set", s.envVar())
	}

	var credential Credential
	if err := json.Unmarshal([]byte(raw), &credential); err != nil {
		return Credential{}, fmt.Errorf("decode %s: %w", s.envVar(), err)
	}
	return credential, nil
}

// Save encodes and persists the credential to the configured environment variable.
func (s EnvSource) Save(credential Credential) error {
	if err := credential.Admit(); err != nil {
		return err
	}
	raw, err := json.Marshal(credential)
	if err != nil {
		return fmt.Errorf("encode %s: %w", s.envVar(), err)
	}
	if err := os.Setenv(s.envVar(), string(raw)); err != nil {
		return fmt.Errorf("set %s: %w", s.envVar(), err)
	}
	return nil
}

// Delete removes the configured worker credential environment variable.
func (s EnvSource) Delete() error {
	return os.Unsetenv(s.envVar())
}

// TokenFunc returns a token provider that refreshes credentials within 60 seconds of expiry.
func (s EnvSource) TokenFunc() func(context.Context) (string, error) {
	return func(ctx context.Context) (string, error) {
		credential, err := s.Load()
		if err != nil {
			return "", err
		}
		if !s.shouldRefresh(credential) {
			return credential.AccessToken, nil
		}
		if s.RefreshFunc == nil {
			return "", errors.New("worker credential refresh required but no refresh function configured")
		}

		refreshed, err := s.RefreshFunc(ctx, credential)
		if err != nil {
			return "", err
		}
		if err := s.Save(refreshed); err != nil {
			return "", err
		}
		return refreshed.AccessToken, nil
	}
}

func (s EnvSource) envVar() string {
	if s.EnvVar != "" {
		return s.EnvVar
	}
	return EnvCredentialVariable
}

func (s EnvSource) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s EnvSource) shouldRefresh(credential Credential) bool {
	return !credential.AccessTokenExpiry.After(s.now().Add(refreshSkew))
}

// Admit validates and retains every token before publication, save or refresh.
func (c Credential) Admit() error {
	var values []string
	if c.AccessToken != "" {
		values = append(values, c.AccessToken)
	}
	if c.RefreshToken != "" {
		values = append(values, c.RefreshToken)
	}
	return redaction.Issued.Admit(values...)
}
