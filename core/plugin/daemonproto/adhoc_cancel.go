package daemonproto

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"time"
)

func NewAdhocCancelClaims(ref AdhocEffectReference, id string, now, until time.Time) (AdhocCancelClaims, error) {
	digest, err := AdhocReferenceClaimsDigest(ref.Claims)
	if err != nil {
		return AdhocCancelClaims{}, err
	}
	c := ref.Claims
	return AdhocCancelClaims{Version: 1, Action: "cancel", IssuerID: c.IssuerID, IssuerEpoch: c.IssuerEpoch, KeyID: c.KeyID, Audience: c.Audience, ProviderNamespace: c.ProviderNamespace, StoreID: c.StoreID, ProviderPartition: c.ProviderPartition, ReferenceID: c.ReferenceID, ReferenceClaimsDigest: digest, OperationID: c.OperationID, RequestDigest: c.RequestDigest, CancellationID: id, IssuedAt: now, NotBefore: now, AdmitUntil: until}, nil
}

func validAdhocCancellation(p AdhocCancelParams) bool {
	c, r := p.Claims, p.Reference.Claims
	digest, err := AdhocReferenceClaimsDigest(r)
	return err == nil && c.Version == 1 && c.Action == "cancel" && adhocID(c.CancellationID) && c.IssuerID == r.IssuerID && c.IssuerEpoch == r.IssuerEpoch && c.KeyID == r.KeyID && c.Audience == r.Audience && c.ProviderNamespace == r.ProviderNamespace && c.StoreID == r.StoreID && c.ProviderPartition == r.ProviderPartition && c.ReferenceID == r.ReferenceID && c.ReferenceClaimsDigest == digest && c.OperationID == r.OperationID && c.RequestDigest == r.RequestDigest && validAdhocInstant(c.IssuedAt) && validAdhocInstant(c.NotBefore) && validAdhocInstant(c.AdmitUntil) && !c.IssuedAt.Before(c.NotBefore) && c.IssuedAt.Before(c.AdmitUntil)
}

func SignAdhocCancellation(c AdhocCancelClaims, ref AdhocEffectReference, key ed25519.PrivateKey) (AdhocCancelParams, error) {
	p := AdhocCancelParams{Claims: c, Reference: ref}
	if !validAdhocCancellation(p) || len(key) != ed25519.PrivateKeySize {
		return p, AdhocReferenceFailure("adhoc_reference_invalid")
	}
	digest, err := adhocDigest(c)
	if err != nil {
		return p, err
	}
	p.Signature = base64.RawURLEncoding.EncodeToString(ed25519.Sign(key, []byte(AdhocCancelDomain+"\x00"+digest)))
	return p, nil
}

type VerifiedAdhocCancellation struct {
	claims      AdhocCancelClaims
	historyOnly bool
}

func (v VerifiedAdhocCancellation) FirstUseAt(now time.Time, skew time.Duration) error {
	if v.historyOnly {
		return AdhocReferenceFailure("adhoc_reference_stale")
	}
	return adhocValidity(now, skew, v.claims.NotBefore, v.claims.AdmitUntil)
}
func AuthenticateAdhocCancellation(p AdhocCancelParams, trust AdhocEffectTrust) (VerifiedAdhocCancellation, error) {
	if !validAdhocCancellation(p) {
		return VerifiedAdhocCancellation{}, AdhocReferenceFailure("adhoc_reference_invalid")
	}
	ref, err := authenticateAdhocReference(p.Reference, trust)
	if err != nil {
		return VerifiedAdhocCancellation{}, err
	}
	digest, err := adhocDigest(p.Claims)
	if err != nil {
		return VerifiedAdhocCancellation{}, err
	}
	key := trust.Keys[p.Claims.KeyID]
	sig, err := base64.RawURLEncoding.DecodeString(p.Signature)
	if err != nil || !validAdhocSignature(p.Signature) || !ed25519.Verify(key.PublicKey, []byte(AdhocCancelDomain+"\x00"+digest), sig) {
		return VerifiedAdhocCancellation{}, AdhocReferenceFailure("adhoc_reference_issuer_untrusted")
	}
	return VerifiedAdhocCancellation{claims: p.Claims, historyOnly: ref.historyOnly}, nil
}
func DecodeAdhocCancelParams(raw json.RawMessage) (AdhocCancelParams, error) {
	p, err := DecodeLifecycle[AdhocCancelParams](raw, func(v any) (bool, bool) {
		x, ok := v.(AdhocCancelParams)
		return ok && validAdhocCancellation(x) && validAdhocSignature(x.Signature) && validAdhocSignature(x.Reference.Signature), ok
	})
	if err != nil {
		return p, AdhocReferenceFailure("adhoc_reference_invalid")
	}
	return p, nil
}
