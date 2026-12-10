package daemonproto

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"maps"
	"strconv"
	"sync"
)

const MethodTaskAdhocAttach = "task_adhoc_attach"
const AdhocIssuerAttachmentDomain = "weft/adhoc-issuer-attachment/v1"
const adhocAttachmentLimit = 16 << 10

type AdhocLaunchBootstrap struct {
	Version         int               `json:"version"`
	HostIncarnation string            `json:"host_incarnation"`
	Audience        string            `json:"audience"`
	KeyID           string            `json:"key_id"`
	PublicKey       ed25519.PublicKey `json:"public_key"`
}
type AdhocIssuerAttachmentClaims struct {
	Version             int    `json:"version"`
	HostIncarnation     string `json:"host_incarnation"`
	LaunchKeyID         string `json:"launch_key_id"`
	ProviderIncarnation string `json:"provider_incarnation"`
	Sequence            string `json:"sequence"`
	AdhocAttachmentScope
	IssuerContext AdhocIssuerBootstrap `json:"issuer_context"`
}
type AdhocIssuerAttachment struct {
	Claims    AdhocIssuerAttachmentClaims `json:"claims"`
	Signature string                      `json:"signature"`
}
type AdhocIssuerAttachmentResult struct {
	Version             int    `json:"version"`
	HostIncarnation     string `json:"host_incarnation"`
	ProviderIncarnation string `json:"provider_incarnation"`
	Sequence            string `json:"sequence"`
	AttachmentDigest    string `json:"attachment_digest"`
}

func DecodeAdhocLaunchBootstrap(raw json.RawMessage) (AdhocLaunchBootstrap, error) {
	if len(raw) > 2<<10 {
		return AdhocLaunchBootstrap{}, AdhocReferenceFailure("adhoc_reference_issuer_untrusted")
	}
	p, err := DecodeLifecycle[AdhocLaunchBootstrap](raw, func(v any) (bool, bool) { x, ok := v.(AdhocLaunchBootstrap); return ok && validAdhocLaunch(x), ok })
	if err != nil {
		return p, AdhocReferenceFailure("adhoc_reference_bootstrap_required")
	}
	return p, nil
}
func validAdhocLaunch(p AdhocLaunchBootstrap) bool {
	return p.Version == 2 && ValidAdhocNonce(p.HostIncarnation) && adhocID(p.Audience) && adhocID(p.KeyID) && len(p.PublicKey) == ed25519.PublicKeySize
}
func attachmentSequence(value string) (uint64, bool) {
	n, err := strconv.ParseUint(value, 10, 64)
	return n, err == nil && n > 0 && strconv.FormatUint(n, 10) == value
}
func validIssuerAttachment(c AdhocIssuerAttachmentClaims) bool {
	_, ok := attachmentSequence(c.Sequence)
	if c.Version != 1 || !ValidAdhocNonce(c.HostIncarnation) || !ValidAdhocNonce(c.ProviderIncarnation) || !adhocID(c.LaunchKeyID) || !ok || !validAdhocScope(c.Task("scope", "scope", "1")) || c.IssuerContext.Audience != c.Audience || len(c.IssuerContext.Keys) != 1 {
		return false
	}
	raw, err := json.Marshal(c.IssuerContext)
	if err != nil {
		return false
	}
	_, err = DecodeAdhocIssuerBootstrap(raw)
	return err == nil
}
func issuerAttachmentDigest(c AdhocIssuerAttachmentClaims) (string, error) {
	raw, err := json.Marshal(c)
	if err != nil || len(raw) > adhocAttachmentLimit || !validIssuerAttachment(c) {
		return "", AdhocReferenceFailure("adhoc_reference_invalid")
	}
	return DispatchRequestDigest(raw)
}

// signAdhocDigest is shared encoding/cryptography; it grants no authority.
func signAdhocDigest(domain, digest string, key ed25519.PrivateKey) (string, error) {
	if len(key) != ed25519.PrivateKeySize {
		return "", AdhocReferenceFailure("adhoc_reference_invalid")
	}
	return base64.RawURLEncoding.EncodeToString(ed25519.Sign(key, []byte(domain+"\x00"+digest))), nil
}
func verifyAdhocDigest(domain, digest, signature string, key ed25519.PublicKey) bool {
	sig, err := base64.RawURLEncoding.DecodeString(signature)
	return err == nil && validAdhocSignature(signature) && len(key) == ed25519.PublicKeySize && ed25519.Verify(key, []byte(domain+"\x00"+digest), sig)
}
func SignAdhocIssuerAttachment(c AdhocIssuerAttachmentClaims, key ed25519.PrivateKey) (AdhocIssuerAttachment, error) {
	digest, err := issuerAttachmentDigest(c)
	if err != nil {
		return AdhocIssuerAttachment{}, err
	}
	signature, err := signAdhocDigest(AdhocIssuerAttachmentDomain, digest, key)
	return AdhocIssuerAttachment{Claims: c, Signature: signature}, err
}
func DecodeAdhocIssuerAttachment(raw json.RawMessage) (AdhocIssuerAttachment, error) {
	if len(raw) > adhocAttachmentLimit {
		return AdhocIssuerAttachment{}, AdhocReferenceFailure("adhoc_reference_invalid")
	}
	p, err := DecodeLifecycle[AdhocIssuerAttachment](raw, func(v any) (bool, bool) {
		x, ok := v.(AdhocIssuerAttachment)
		return ok && validIssuerAttachment(x.Claims) && validAdhocSignature(x.Signature), ok
	})
	if err != nil {
		return p, AdhocReferenceFailure("adhoc_reference_invalid")
	}
	return p, nil
}
func AuthenticateAdhocIssuerAttachment(p AdhocIssuerAttachment, launch AdhocLaunchBootstrap, incarnation string, scope AdhocAttachmentScope) (AdhocIssuerAttachmentResult, error) {
	c := p.Claims
	digest, err := issuerAttachmentDigest(c)
	if err != nil {
		return AdhocIssuerAttachmentResult{}, err
	}
	if !validAdhocLaunch(launch) || c.HostIncarnation != launch.HostIncarnation || c.LaunchKeyID != launch.KeyID || c.ProviderIncarnation != incarnation || c.Audience != launch.Audience || !verifyAdhocDigest(AdhocIssuerAttachmentDomain, digest, p.Signature, launch.PublicKey) {
		return AdhocIssuerAttachmentResult{}, AdhocReferenceFailure("adhoc_reference_issuer_untrusted")
	}
	if c.AdhocAttachmentScope != scope {
		return AdhocIssuerAttachmentResult{}, AdhocReferenceFailure("adhoc_reference_scope_mismatch")
	}
	return AdhocIssuerAttachmentResult{1, c.HostIncarnation, c.ProviderIncarnation, c.Sequence, digest}, nil
}
func DecodeAdhocIssuerAttachmentResult(raw json.RawMessage, request AdhocIssuerAttachment) (AdhocIssuerAttachmentResult, error) {
	digest, err := issuerAttachmentDigest(request.Claims)
	if err != nil {
		return AdhocIssuerAttachmentResult{}, err
	}
	expected := AdhocIssuerAttachmentResult{1, request.Claims.HostIncarnation, request.Claims.ProviderIncarnation, request.Claims.Sequence, digest}
	p, err := DecodeLifecycle[AdhocIssuerAttachmentResult](raw, func(v any) (bool, bool) { x, ok := v.(AdhocIssuerAttachmentResult); return ok && x == expected, ok })
	if err != nil {
		return p, AdhocReferenceFailure("adhoc_reference_reused")
	}
	return p, nil
}

// AdhocIssuerAttachments authenticates in-memory launch trust only. Durable
// effect consumption, cancellation, clocks and lease authority remain external.
type AdhocIssuerAttachments struct {
	mu          sync.Mutex
	launch      AdhocLaunchBootstrap
	incarnation string
	scope       AdhocAttachmentScope
	last        AdhocIssuerAttachmentResult
	bootstrap   AdhocIssuerBootstrap
}

func NewAdhocIssuerAttachments(launch AdhocLaunchBootstrap, incarnation string, scope AdhocAttachmentScope) *AdhocIssuerAttachments {
	launch.PublicKey = append(ed25519.PublicKey(nil), launch.PublicKey...)
	return &AdhocIssuerAttachments{launch: launch, incarnation: incarnation, scope: scope, bootstrap: AdhocIssuerBootstrap{Version: 1, Audience: scope.Audience, Keys: make(map[string]AdhocVerificationKey)}}
}
func (s *AdhocIssuerAttachments) Attach(p AdhocIssuerAttachment) (AdhocIssuerAttachmentResult, error) {
	ack, err := AuthenticateAdhocIssuerAttachment(p, s.launch, s.incarnation, s.scope)
	if err != nil {
		return ack, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	next, _ := attachmentSequence(ack.Sequence)
	previous, _ := attachmentSequence(s.last.Sequence)
	if next < previous {
		return AdhocIssuerAttachmentResult{}, AdhocReferenceFailure("adhoc_reference_stale")
	}
	if next == previous {
		if ack != s.last {
			return AdhocIssuerAttachmentResult{}, AdhocReferenceFailure("adhoc_reference_reused")
		}
		return s.last, nil
	}
	for id, key := range p.Claims.IssuerContext.Keys {
		if old, ok := s.bootstrap.Keys[id]; ok && (old.IssuerID != key.IssuerID || old.IssuerEpoch != key.IssuerEpoch || old.Audience != key.Audience || !old.PublicKey.Equal(key.PublicKey) || (old.HistoryOnly && !key.HistoryOnly)) {
			return AdhocIssuerAttachmentResult{}, AdhocReferenceFailure("adhoc_reference_reused")
		}
	}
	for id, key := range p.Claims.IssuerContext.Keys {
		key.PublicKey = append(ed25519.PublicKey(nil), key.PublicKey...)
		s.bootstrap.Keys[id] = key
	}
	s.bootstrap.ClockSkewNS = max(s.bootstrap.ClockSkewNS, p.Claims.IssuerContext.ClockSkewNS)
	s.last = ack
	return ack, nil
}
func (s *AdhocIssuerAttachments) Bootstrap() AdhocIssuerBootstrap {
	s.mu.Lock()
	defer s.mu.Unlock()
	b := s.bootstrap
	b.Keys = maps.Clone(b.Keys)
	for id, key := range b.Keys {
		key.PublicKey = append(ed25519.PublicKey(nil), key.PublicKey...)
		b.Keys[id] = key
	}
	return b
}
