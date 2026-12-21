package daemonproto

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/core/plugin/transport"
)

func AdhocReferenceFailure(kind string) *transport.ProtocolError {
	if !adhocReferenceErrorKind(kind) {
		kind = "adhoc_reference_provider_unavailable"
	}
	code := transport.ProtocolCodeConflict
	if kind == "adhoc_reference_invalid" || kind == "adhoc_reference_required" || kind == "adhoc_reference_issuer_untrusted" {
		code = CodeInvalidParams
	}
	return ErrorWithKind(code, "ad hoc reference refused", kind)
}

// adhocReferenceInvalid preserves the strict decoder's value-free rule and JSON
// path when a malformed command caused the refusal. Envelope and semantic
// failures keep the plain refusal with no strict detail.
func adhocReferenceInvalid(err error) *transport.ProtocolError {
	out := AdhocReferenceFailure("adhoc_reference_invalid")
	var protocol *transport.ProtocolError
	if errors.As(err, &protocol) {
		copyAdhocStrictDetails(out, protocol)
	}
	return out
}

func copyAdhocStrictDetails(dst, src *transport.ProtocolError) {
	if src == nil || src.ErrorKind() != "strict_json_upgrade_required" {
		return
	}
	copyAdhocRulePath(dst, src)
}

// adhocCommandStrictInvalid carries the jsonstrict rule and value-free JSON path
// for a malformed command. The path is relative to the command payload.
func adhocCommandStrictInvalid(rule, path string) *transport.ProtocolError {
	e := ErrorWithKind(CodeInvalidParams, "ad hoc command refused", "strict_json_upgrade_required")
	e.Details["rule"] = rule
	e.Details["path"] = path
	return e
}

// strictDecodeDetail reports the strict decoder's rule and value-free path when
// raw does not match out's strict shape. It exists so the ad hoc reference path
// can name a malformed command key without changing any other lifecycle decoder.
func strictDecodeDetail(raw json.RawMessage, out any) (string, string, bool) {
	err := jsonstrict.Decode(raw, out, jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth), jsonstrict.WithMaxBytes(jsonstrict.OpenMaxBytes))
	var strict *jsonstrict.Error
	if errors.As(err, &strict) {
		return strict.Rule, strict.Path, true
	}
	return "", "", false
}

// adhocStrictPathMaxBytes bounds the value-free JSON path copied from an
// untrusted provider error.
const adhocStrictPathMaxBytes = 256

// copyAdhocRulePath forwards only the decoder-owned metadata keys, and only when
// both have exactly the shapes jsonstrict produces. Every other detail, including
// any caller-supplied value, is dropped.
func copyAdhocRulePath(dst, src *transport.ProtocolError) {
	if dst == nil || src == nil {
		return
	}
	rule, _ := src.Details["rule"].(string)
	path, _ := src.Details["path"].(string)
	if !jsonstrict.KnownRule(rule) || !jsonstrict.ValidPath(path) || len(path) > adhocStrictPathMaxBytes {
		return
	}
	dst.Details["rule"] = rule
	dst.Details["path"] = path
}

func adhocReferenceErrorKind(kind string) bool {
	switch kind {
	case "adhoc_issuer_authority_absent", "adhoc_issuer_authority_unsafe", "adhoc_reference_journal_rollback", "adhoc_reference_receipt_missing", "adhoc_reference_bootstrap_required", "adhoc_reference_cancelled", "adhoc_reference_cross_lease", "adhoc_reference_expired", "adhoc_reference_invalid", "adhoc_reference_issuer_untrusted", "adhoc_reference_legacy_recovery_required", "adhoc_reference_recovery_required", "adhoc_reference_required", "adhoc_reference_reused", "adhoc_reference_scope_mismatch", "adhoc_reference_stale", "adhoc_reference_provider_unavailable":
		return true
	}
	return false
}

// RedactAdhocProviderError constructs a fresh envelope. Unknown backend errors
// and nested causes are never formatted, copied into Details, or unwrapped.
func RedactAdhocProviderError(err error) error {
	if err == nil {
		return nil
	}
	if p, ok := err.(*transport.ProtocolError); ok && p != nil && adhocReferenceErrorKind(p.ErrorKind()) {
		out := AdhocReferenceFailure(p.ErrorKind())
		if p.ErrorKind() == "adhoc_reference_invalid" {
			copyAdhocRulePath(out, p)
		}
		return out
	}
	return AdhocReferenceFailure("adhoc_reference_provider_unavailable")
}

func adhocDigest(value any) (string, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return "", AdhocReferenceFailure("adhoc_reference_invalid")
	}
	return DispatchRequestDigest(raw)
}

func AdhocOperationDigest(op AdhocEffectOperation) (string, error) {
	if !validAdhocOperation(op) {
		return "", AdhocReferenceFailure("adhoc_reference_invalid")
	}
	return adhocDigest(op)
}

func AdhocReferenceClaimsDigest(c AdhocEffectClaims) (string, error) {
	if !validAdhocClaims(c) {
		return "", AdhocReferenceFailure("adhoc_reference_invalid")
	}
	return adhocDigest(c)
}

// AdhocLeaseFingerprint is computed by the host. Providers never receive token.
func AdhocLeaseFingerprint(issuer, token, generation string) (string, error) {
	if !adhocID(issuer) || !adhocID(token) || !ValidLifecycleGeneration(generation) {
		return "", AdhocReferenceFailure("adhoc_reference_invalid")
	}
	return adhocDigest(struct {
		Domain     string `json:"domain"`
		Issuer     string `json:"issuer_id"`
		Token      string `json:"token"`
		Generation string `json:"generation"`
	}{"weft/adhoc-lease-binding/v1", issuer, token, generation})
}

// SignAdhocEffectReference is pure encoding/cryptography, not effect admission.
// Only the host issuer may publish its result after durable admission.
func SignAdhocEffectReference(c AdhocEffectClaims, key ed25519.PrivateKey) (AdhocEffectReference, error) {
	digest, err := AdhocReferenceClaimsDigest(c)
	if err != nil || len(key) != ed25519.PrivateKeySize {
		return AdhocEffectReference{}, AdhocReferenceFailure("adhoc_reference_invalid")
	}
	signature, err := signAdhocDigest(AdhocReferenceDomain, digest, key)
	return AdhocEffectReference{Claims: c, Signature: signature}, err
}

func DecodeAdhocEffectParams(raw json.RawMessage) (AdhocEffectParams, error) {
	p, err := DecodeLifecycle[AdhocEffectParams](raw, func(v any) (bool, bool) {
		_, ok := v.(AdhocEffectParams)
		return ok, ok
	})
	if err != nil {
		return p, AdhocReferenceFailure("adhoc_reference_invalid")
	}
	if err = validateAdhocOperation(p.Operation); err != nil {
		return p, adhocReferenceInvalid(err)
	}
	if !validAdhocClaims(p.Reference.Claims) || !validAdhocSignature(p.Reference.Signature) {
		return p, AdhocReferenceFailure("adhoc_reference_invalid")
	}
	return p, nil
}

// VerifiedAdhocReference authenticates immutable facts. A provider must perform
// FirstUseAt in each native transaction attempt, after exact historical lookup.
type VerifiedAdhocReference struct {
	claims       AdhocEffectClaims
	claimsDigest string
	historyOnly  bool
}

func (v VerifiedAdhocReference) ClaimsDigest() string { return v.claimsDigest }
func (v VerifiedAdhocReference) FirstUseAt(now time.Time, skew time.Duration) error {
	if v.historyOnly {
		return AdhocReferenceFailure("adhoc_reference_stale")
	}
	return adhocValidity(now, skew, v.claims.NotBefore, v.claims.AdmitUntil)
}

// adhocValidity tolerates the inclusive lower bound but keeps the exclusive upper
// bound conservative: published rights may be used despite clock lag, but clock
// uncertainty must not extend their authority past the admission deadline.
func adhocValidity(now time.Time, skew time.Duration, before, until time.Time) error {
	if now.IsZero() || skew < 0 || skew > time.Hour || now.Add(skew).Before(before) || !now.Add(skew).Before(until) {
		return AdhocReferenceFailure("adhoc_reference_expired")
	}
	return nil
}

func AuthenticateAdhocEffectReference(p AdhocEffectParams, trust AdhocEffectTrust) (VerifiedAdhocReference, error) {
	c := p.Reference.Claims
	verified, err := authenticateAdhocReference(p.Reference, trust)
	if err != nil {
		return verified, err
	}
	if err := validateAdhocOperation(p.Operation); err != nil {
		return VerifiedAdhocReference{}, adhocReferenceInvalid(err)
	}
	if p.Operation.Scope != c.AdhocEffectScope {
		return VerifiedAdhocReference{}, AdhocReferenceFailure("adhoc_reference_scope_mismatch")
	}
	left, e1 := adhocDigest(c.AdhocEffectBinding)
	right, e2 := adhocDigest(p.Operation.AdhocEffectBinding)
	opDigest, e3 := AdhocOperationDigest(p.Operation)
	if e1 != nil || e2 != nil || e3 != nil || left != right || opDigest != c.RequestDigest {
		return VerifiedAdhocReference{}, AdhocReferenceFailure("adhoc_reference_reused")
	}
	return verified, nil
}

func authenticateAdhocReference(ref AdhocEffectReference, trust AdhocEffectTrust) (VerifiedAdhocReference, error) {
	c := ref.Claims
	digest, err := AdhocReferenceClaimsDigest(c)
	if err != nil {
		return VerifiedAdhocReference{}, AdhocReferenceFailure("adhoc_reference_invalid")
	}
	key, ok := trust.Keys[c.KeyID]
	if !ok || len(key.PublicKey) != ed25519.PublicKeySize || key.IssuerID != c.IssuerID || key.IssuerEpoch != c.IssuerEpoch || key.Audience != c.Audience || !verifyAdhocDigest(AdhocReferenceDomain, digest, ref.Signature, key.PublicKey) {
		return VerifiedAdhocReference{}, AdhocReferenceFailure("adhoc_reference_issuer_untrusted")
	}
	if c.AdhocEffectScope != trust.Scope {
		return VerifiedAdhocReference{}, AdhocReferenceFailure("adhoc_reference_scope_mismatch")
	}
	if trust.LeaseFingerprint != "" && (trust.LeaseFingerprint != c.LeaseFingerprint || trust.LeaseGeneration != c.LeaseGeneration) {
		return VerifiedAdhocReference{}, AdhocReferenceFailure("adhoc_reference_cross_lease")
	}
	return VerifiedAdhocReference{claims: c, claimsDigest: digest, historyOnly: key.HistoryOnly}, nil
}

// MatchAdhocReservation compares the immutable binding retained by a provider's
// guard with a later authenticated operation. Phase and operation identity vary;
// the reservation's issuer epoch and acquisition never do.
func MatchAdhocReservation(current AdhocEffectClaims, next AdhocEffectClaims) error {
	left, e1 := adhocDigest(current.Run)
	right, e2 := adhocDigest(next.Run)
	if e1 != nil || e2 != nil || left != right || current.IssuerID != next.IssuerID || current.IssuerEpoch != next.IssuerEpoch || current.AdhocEffectScope != next.AdhocEffectScope || current.ExecutionID != next.ExecutionID || current.LeaseFingerprint != next.LeaseFingerprint || current.LeaseGeneration != next.LeaseGeneration || current.BindingID != next.BindingID || current.ReservationID != next.ReservationID || current.ActorID != next.ActorID {
		return AdhocReferenceFailure("adhoc_reference_cross_lease")
	}
	return nil
}

func adhocID(s string) bool {
	return ValidLifecycleID(s) && utf8.ValidString(s) && !strings.ContainsRune(s, 0)
}
func validAdhocSignature(s string) bool {
	b, err := base64.RawURLEncoding.DecodeString(s)
	return err == nil && len(b) == ed25519.SignatureSize && base64.RawURLEncoding.EncodeToString(b) == s
}

// ValidAdhocNonce reports whether s is a canonical 256-bit protocol nonce.
func ValidAdhocNonce(s string) bool {
	b, err := base64.RawURLEncoding.DecodeString(s)
	return err == nil && len(b) == 32 && base64.RawURLEncoding.EncodeToString(b) == s
}
func validAdhocScope(s AdhocEffectScope) bool {
	for _, id := range []string{s.Audience, s.ProviderNamespace, s.StoreID, s.ProviderPartition, s.TaskRef, s.TaskLifetime} {
		if !adhocID(id) {
			return false
		}
	}
	// The issuer validates its physical path. A remote provider binds this string
	// exactly and must not reinterpret it using the provider OS's path rules.
	return ValidLifecycleGeneration(s.TaskGeneration) && strings.TrimSpace(s.SourceRoot) != "" && len(s.SourceRoot) <= 4096 && utf8.ValidString(s.SourceRoot) && !strings.ContainsRune(s.SourceRoot, 0)
}
func validAdhocInstant(t time.Time) bool { _, offset := t.Zone(); return !t.IsZero() && offset == 0 }

func AdhocEffectMode(kind string) string {
	switch kind {
	case "reserve":
		return "acquiring"
	case "release", AdhocAuditedRelease:
		return "recovery"
	case "complete", "fail", "escalate":
		return "settling"
	case "activate", "progress", "state", "gate", "artifact", "close":
		return "active"
	default:
		return ""
	}
}

func validAdhocBinding(b AdhocEffectBinding) bool {
	r := b.Run
	for _, id := range []string{r.RunID, b.ExecutionID, b.BindingID, b.ReservationID, b.ActorID, b.OperationID} {
		if !adhocID(id) {
			return false
		}
	}
	if r.Attempt == 0 || r.Attempt > math.MaxInt64 || r.Placement != "adhoc" || !validAdhocInstant(r.DispatchedAt) || (r.PredecessorRunID != "" && !adhocID(r.PredecessorRunID)) || !ValidLifecycleDigest(b.LeaseFingerprint) || !ValidLifecycleGeneration(b.LeaseGeneration) || b.BindingRevision == 0 || !slices.Contains([]string{"requested", "reserved", "active", "close_pending", "held"}, b.BindingPhase) || b.Mode == "" || b.Mode != AdhocEffectMode(b.Kind) {
		return false
	}
	if b.Mode == "recovery" {
		return ValidLifecycleDigest(b.DrainID) && b.Stage == nil
	}
	return b.DrainID == "" && (b.Stage == nil || b.Kind == "artifact")
}
func validAdhocOperation(op AdhocEffectOperation) bool {
	return validateAdhocOperation(op) == nil
}

func validateAdhocOperation(op AdhocEffectOperation) error {
	if op.Version != AdhocEffectVersion || !validAdhocScope(op.Scope) || !validAdhocBinding(op.AdhocEffectBinding) {
		return AdhocReferenceFailure("adhoc_reference_invalid")
	}
	command, err := DecodeAdhocOperationCommand(op)
	if err != nil {
		var target any = &TaskAdhocCommand{}
		if op.Kind == AdhocAuditedRelease {
			target = &AdhocAuditedReleaseCommand{}
		}
		if rule, path, ok := strictDecodeDetail(op.Command, target); ok {
			return adhocCommandStrictInvalid(rule, path)
		}
		return err
	}
	if op.Stage != nil {
		if command.Artifact == nil {
			return AdhocReferenceFailure("adhoc_reference_invalid")
		}
		return ValidateAdhocStageWitness(*op.Stage, op, *command.Artifact)
	}
	if command.Artifact != nil && command.Artifact.Binding.Actor != op.ActorID {
		return AdhocReferenceFailure("adhoc_reference_invalid")
	}
	return nil
}
func validAdhocClaims(c AdhocEffectClaims) bool {
	return c.Version == AdhocReferenceVersion && adhocID(c.IssuerID) && adhocID(c.IssuerEpoch) && adhocID(c.KeyID) && ValidAdhocNonce(c.ReferenceID) && validAdhocScope(c.AdhocEffectScope) && validAdhocBinding(c.AdhocEffectBinding) && ValidLifecycleDigest(c.RequestDigest) && validAdhocInstant(c.IssuedAt) && validAdhocInstant(c.NotBefore) && validAdhocInstant(c.AdmitUntil) && !c.IssuedAt.Before(c.NotBefore) && c.IssuedAt.Before(c.AdmitUntil)
}
