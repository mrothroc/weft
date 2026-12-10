package conformancetest

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
)

// AdhocIssuer is a signing fixture only. It supplies no host authority/storage
// implementation; providers share this fixture and the portable case suite.
type AdhocIssuer struct {
	key        ed25519.PrivateKey
	Now        time.Time
	dispatched time.Time
}

func NewAdhocIssuer(t *testing.T) *AdhocIssuer {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 27, 12, 0, 0, 0, time.UTC)
	return &AdhocIssuer{key: key, Now: now, dispatched: now}
}
func (i *AdhocIssuer) Keys(audience string) map[string]daemonproto.AdhocVerificationKey {
	return map[string]daemonproto.AdhocVerificationKey{"fixture-key": {IssuerID: "fixture-issuer", IssuerEpoch: "fixture-epoch", Audience: audience, PublicKey: i.key.Public().(ed25519.PublicKey)}}
}
func (i *AdhocIssuer) Operation(scope daemonproto.AdhocEffectScope, kind, id string) daemonproto.AdhocEffectOperation {
	phase := "active"
	if kind == "reserve" {
		phase = "requested"
	}
	drain := ""
	if kind == "release" {
		drain = strings.Repeat("d", 64)
	}
	return daemonproto.AdhocEffectOperation{Version: 2, Scope: scope, AdhocEffectBinding: daemonproto.AdhocEffectBinding{AdhocReceiptBinding: daemonproto.AdhocReceiptBinding{AdhocCorrelation: daemonproto.AdhocCorrelation{Run: daemonproto.AdhocRunBinding{RunID: "fixture-run", Attempt: 1, DispatchedAt: i.dispatched, Placement: "adhoc"}, ExecutionID: "fixture-execution", LeaseFingerprint: strings.Repeat("a", 64), LeaseGeneration: "1", BindingID: "fixture-binding", ReservationID: "fixture-reservation", ActorID: "fixture-actor", OperationID: id, Kind: kind}, BindingPhase: phase, BindingRevision: 1}, Mode: daemonproto.AdhocEffectMode(kind), DrainID: drain}, Command: json.RawMessage(`{}`)}
}
func (i *AdhocIssuer) Sign(t *testing.T, op daemonproto.AdhocEffectOperation) daemonproto.AdhocEffectParams {
	t.Helper()
	digest, err := daemonproto.AdhocOperationDigest(op)
	if err != nil {
		t.Fatal(err)
	}
	var id [32]byte
	if _, err = rand.Read(id[:]); err != nil {
		t.Fatal(err)
	}
	c := daemonproto.AdhocEffectClaims{Version: 1, IssuerID: "fixture-issuer", IssuerEpoch: "fixture-epoch", KeyID: "fixture-key", ReferenceID: base64.RawURLEncoding.EncodeToString(id[:]), AdhocEffectScope: op.Scope, AdhocEffectBinding: op.AdhocEffectBinding, RequestDigest: digest, IssuedAt: i.Now, NotBefore: i.Now, AdmitUntil: i.Now.Add(time.Minute)}
	ref, err := daemonproto.SignAdhocEffectReference(c, i.key)
	if err != nil {
		t.Fatal(err)
	}
	return daemonproto.AdhocEffectParams{Operation: op, Reference: ref}
}
func (i *AdhocIssuer) Cancel(t *testing.T, p daemonproto.AdhocEffectParams) daemonproto.AdhocCancelParams {
	t.Helper()
	c, err := daemonproto.NewAdhocCancelClaims(p.Reference, "cancel-"+p.Reference.Claims.ReferenceID, i.Now, i.Now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	control, err := daemonproto.SignAdhocCancellation(c, p.Reference, i.key)
	if err != nil {
		t.Fatal(err)
	}
	return control
}

// Resign constructs an adversarial, correctly authenticated conflicting reuse.
// It is a test issuer operation, never provider admission or a trust bootstrap.
func (i *AdhocIssuer) Resign(t *testing.T, p daemonproto.AdhocEffectParams) daemonproto.AdhocEffectParams {
	t.Helper()
	digest, err := daemonproto.AdhocOperationDigest(p.Operation)
	if err != nil {
		t.Fatal(err)
	}
	p.Reference.Claims.AdhocEffectScope = p.Operation.Scope
	p.Reference.Claims.AdhocEffectBinding = p.Operation.AdhocEffectBinding
	p.Reference.Claims.RequestDigest = digest
	p.Reference, err = daemonproto.SignAdhocEffectReference(p.Reference.Claims, i.key)
	if err != nil {
		t.Fatal(err)
	}
	return p
}
