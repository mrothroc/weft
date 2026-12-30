package plugin

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"wefthq.dev/weft/core/jsonstrict"
)

// Lease-root authority is independent of evidence and of any plugin's policy.
const LeaseRootContract = "workspace-root-attestation-v1"
const LeaseRootFrameLimit = 16 << 10

var LeaseRootEnvKeys = []string{"WEFT_LEASE_ROOT_VERIFIER", "WEFT_LEASE_ROOT_INCARNATION", "WEFT_LEASE_ROOT_AUDIENCE", "WEFT_LEASE_ROOT_AUTH"}

var ErrLeaseRootExpired = errors.New("lease_root_expired")
var ErrLeaseRootRevoked = errors.New("lease_root_revoked")

// LeaseRootAuthority exposes ordinary-effect authority, never its renewer.
type LeaseRootAuthority interface {
	LeaseRootValidity() (time.Duration, <-chan struct{}, error)
}

type LeaseRootCorrelation struct {
	RunID       string `json:"run_id"`
	ExecutionID string `json:"execution_id"`
	TaskID      string `json:"task_id"`
	// Taskless distinguishes a host-bound ad hoc run from a missing task binding.
	Taskless bool `json:"taskless,omitempty"`
}

func (c LeaseRootCorrelation) Valid() bool {
	return c.RunID != "" && c.ExecutionID != "" && (c.TaskID == "") == c.Taskless
}

type LeaseRootContext struct {
	Version         int    `json:"version"`
	Reference       string `json:"reference"`
	HostIncarnation string `json:"host_incarnation"`
	Audience        string `json:"audience"`
	LeaseRootCorrelation
}

func (c LeaseRootContext) Validate() error {
	if c.Version != 1 || !leaseRootRandomValid(c.Reference) || !leaseRootRandomValid(c.HostIncarnation) || c.Audience == "" || !c.LeaseRootCorrelation.Valid() {
		return errors.New("lease_root_context_invalid")
	}
	return nil
}

type LeaseRootRegistrar interface {
	RegisterLeaseRoot(context.Context, string, LeaseRootAuthority, LeaseRootCorrelation) (LeaseRootContext, func(), error)
}

type rootRegistrarKey struct{}
type rootScopeKey struct{}

func WithLeaseRootRegistrar(ctx context.Context, registrar LeaseRootRegistrar) context.Context {
	return context.WithValue(ctx, rootRegistrarKey{}, registrar)
}
func LeaseRootRegistrarFromContext(ctx context.Context) LeaseRootRegistrar {
	r, _ := ctx.Value(rootRegistrarKey{}).(LeaseRootRegistrar)
	return r
}

type leaseRootScope struct {
	mu          sync.Mutex
	authority   LeaseRootAuthority
	correlation LeaseRootCorrelation
	value       *LeaseRootContext
}

// WithLeaseRootAuthority creates an acquisition-local cell. Its reference is
// populated only by host provisioning, never unmarshaled from engine output.
func WithLeaseRootAuthority(ctx context.Context, authority LeaseRootAuthority, correlation LeaseRootCorrelation) context.Context {
	return context.WithValue(ctx, rootScopeKey{}, &leaseRootScope{authority: authority, correlation: correlation})
}

func ObserveLeaseRoot(ctx context.Context, root string) (func(), error) {
	registrar := LeaseRootRegistrarFromContext(ctx)
	if registrar == nil {
		return func() {}, nil
	}
	scope, _ := ctx.Value(rootScopeKey{}).(*leaseRootScope)
	if scope == nil {
		return nil, errors.New("lease_root_authority_missing")
	}
	value, release, err := registrar.RegisterLeaseRoot(ctx, root, scope.authority, scope.correlation)
	if err != nil {
		return nil, err
	}
	scope.mu.Lock()
	if scope.value != nil {
		scope.mu.Unlock()
		release()
		return nil, errors.New("lease_root_already_registered")
	}
	scope.value = &value
	scope.mu.Unlock()
	return release, nil
}

func LeaseRootFromContext(ctx context.Context) *LeaseRootContext {
	scope, _ := ctx.Value(rootScopeKey{}).(*leaseRootScope)
	if scope == nil {
		return nil
	}
	scope.mu.Lock()
	defer scope.mu.Unlock()
	if scope.value == nil {
		return nil
	}
	copy := *scope.value
	return &copy
}

func LeaseRootRandom() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b[:]), nil
}
func leaseRootRandomValid(s string) bool {
	b, err := base64.RawURLEncoding.DecodeString(s)
	return err == nil && len(b) == 32 && base64.RawURLEncoding.EncodeToString(b) == s
}

type LeaseRootQuery struct {
	Context LeaseRootContext `json:"context"`
	Root    string           `json:"root"`
	Nonce   string           `json:"nonce"`
}
type LeaseRootPermitFrame struct {
	Query     LeaseRootQuery `json:"query"`
	Sequence  uint64         `json:"sequence"`
	Elapsed   int64          `json:"elapsed_ns"`
	Remaining int64          `json:"remaining_ns"`
	Reason    string         `json:"reason,omitempty"`
}
type leaseRootAuthenticated struct {
	Payload json.RawMessage `json:"payload"`
	MAC     string          `json:"mac"`
}

// MACs bind the exact bounded JSON bytes, version and direction.
func EncodeLeaseRootMessage(secret, direction string, value any) (json.RawMessage, error) {
	payload, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	if len(payload) > LeaseRootFrameLimit/2 {
		return nil, errors.New("lease_root_message_too_large")
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(LeaseRootContract + "\x00" + direction + "\x00"))
	mac.Write(payload)
	return json.Marshal(leaseRootAuthenticated{payload, base64.RawURLEncoding.EncodeToString(mac.Sum(nil))})
}

func DecodeLeaseRootMessage(raw []byte, secret, direction string, value any) error {
	var message leaseRootAuthenticated
	if !leaseRootRandomValid(secret) {
		return errors.New("lease_root_bootstrap_invalid")
	}
	if err := jsonstrict.Decode(raw, &message, jsonstrict.WithMaxBytes(LeaseRootFrameLimit)); err != nil {
		return errors.New("lease_root_message_invalid")
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(LeaseRootContract + "\x00" + direction + "\x00"))
	mac.Write(message.Payload)
	tag, err := base64.RawURLEncoding.DecodeString(message.MAC)
	if err != nil || !hmac.Equal(tag, mac.Sum(nil)) {
		return errors.New("lease_root_authentication_failed")
	}
	if err := jsonstrict.Decode(message.Payload, value); err != nil {
		return errors.New("lease_root_message_invalid")
	}
	return nil
}
