package daemonproto

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/transport"
)

func referenceFixture(t *testing.T) (AdhocEffectParams, AdhocEffectTrust, ed25519.PrivateKey, time.Time) {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 27, 12, 0, 0, 0, time.UTC)
	op := AdhocEffectOperation{
		Version: 2,
		Scope:   AdhocEffectScope{Audience: "provider", ProviderNamespace: "namespace", StoreID: "store", ProviderPartition: "partition", TaskRef: "subject", TaskLifetime: "lifetime", TaskGeneration: "1", SourceRoot: "/source"},
		AdhocEffectBinding: AdhocEffectBinding{
			AdhocReceiptBinding: AdhocReceiptBinding{
				AdhocCorrelation: AdhocCorrelation{Run: AdhocRunBinding{RunID: "run", Attempt: 1, DispatchedAt: now, Placement: "adhoc"}, ExecutionID: "execution", LeaseFingerprint: strings.Repeat("a", 64), LeaseGeneration: "1", BindingID: "binding", ReservationID: "reservation", ActorID: "actor", OperationID: "operation", Kind: "reserve"},
				BindingPhase:     "requested", BindingRevision: 1,
			},
			Mode: "acquiring",
		},
		Command: json.RawMessage(`{}`),
	}
	digest, err := AdhocOperationDigest(op)
	if err != nil {
		t.Fatal(err)
	}
	claims := AdhocEffectClaims{Version: 1, IssuerID: "issuer", IssuerEpoch: "epoch", KeyID: "key", ReferenceID: base64.RawURLEncoding.EncodeToString(make([]byte, 32)), AdhocEffectScope: op.Scope, AdhocEffectBinding: op.AdhocEffectBinding, RequestDigest: digest, IssuedAt: now, NotBefore: now.Add(-time.Second), AdmitUntil: now.Add(time.Minute)}
	ref, err := SignAdhocEffectReference(claims, key)
	if err != nil {
		t.Fatal(err)
	}
	trust := AdhocEffectTrust{Scope: op.Scope, Keys: map[string]AdhocVerificationKey{"key": {IssuerID: "issuer", IssuerEpoch: "epoch", Audience: "provider", PublicKey: pub}}}
	return AdhocEffectParams{Operation: op, Reference: ref}, trust, key, now
}

func expectReferenceKind(t *testing.T, err error, kind string) {
	t.Helper()
	var pe *transport.ProtocolError
	if !errors.As(err, &pe) || pe.Details[ErrorKindDetailKey] != kind {
		t.Fatalf("refusal kind: got %v want %s", err, kind)
	}
}

func TestAdhocReferenceIssuerAuthentication(t *testing.T) {
	p, trust, _, now := referenceFixture(t)
	v, err := AuthenticateAdhocEffectReference(p, trust)
	if err != nil {
		t.Fatal(err)
	}
	if err := v.FirstUseAt(now, 0); err != nil {
		t.Fatal(err)
	}
	p.Reference.Signature = base64.RawURLEncoding.EncodeToString(make([]byte, ed25519.SignatureSize))
	_, err = AuthenticateAdhocEffectReference(p, trust)
	expectReferenceKind(t, err, "adhoc_reference_issuer_untrusted")
}

func TestAdhocReferenceCommandNullCannotBeIssued(t *testing.T) {
	for _, raw := range []string{`null`, `{"message":null}`, `{"event":null}`} {
		p, _, _, _ := referenceFixture(t)
		p.Operation.Command = json.RawMessage(raw)
		if _, err := AdhocOperationDigest(p.Operation); err == nil {
			t.Fatalf("issuer accepted command %s which closed ingress cannot recover", raw)
		}
	}
}

func TestAdhocReferenceTrustedScope(t *testing.T) {
	for _, field := range []string{"audience", "namespace", "store", "partition", "task", "lifetime", "generation", "root"} {
		t.Run(field, func(t *testing.T) {
			p, trust, _, _ := referenceFixture(t)
			switch field {
			case "audience":
				trust.Scope.Audience = "other"
			case "namespace":
				trust.Scope.ProviderNamespace = "other"
			case "store":
				trust.Scope.StoreID = "other"
			case "partition":
				trust.Scope.ProviderPartition = "other"
			case "task":
				trust.Scope.TaskRef = "other"
			case "lifetime":
				trust.Scope.TaskLifetime = "other"
			case "generation":
				trust.Scope.TaskGeneration = "2"
			case "root":
				trust.Scope.SourceRoot = "/other"
			}
			_, err := AuthenticateAdhocEffectReference(p, trust)
			expectReferenceKind(t, err, "adhoc_reference_scope_mismatch")
		})
	}
}

func TestAdhocReferenceStaleTyped(t *testing.T) {
	p, trust, _, now := referenceFixture(t)
	key := trust.Keys[p.Reference.Claims.KeyID]
	key.HistoryOnly = true
	trust.Keys[p.Reference.Claims.KeyID] = key
	v, err := AuthenticateAdhocEffectReference(p, trust)
	if err != nil {
		t.Fatal("historical authentication refused:", err)
	}
	expectReferenceKind(t, v.FirstUseAt(now, 0), "adhoc_reference_stale")
}

func TestAdhocReferenceRemoteSourceRootIsBoundString(t *testing.T) {
	p, trust, key, _ := referenceFixture(t)
	p.Operation.Scope.SourceRoot = `C:\source`
	p.Reference.Claims.SourceRoot = p.Operation.Scope.SourceRoot
	trust.Scope = p.Operation.Scope
	digest, err := AdhocOperationDigest(p.Operation)
	if err != nil {
		t.Fatal(err)
	}
	p.Reference.Claims.RequestDigest = digest
	p.Reference, err = SignAdhocEffectReference(p.Reference.Claims, key)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = AuthenticateAdhocEffectReference(p, trust); err != nil {
		t.Fatal("provider interpreted a host path using its own OS:", err)
	}
}

func TestAdhocReferenceRequestBinding(t *testing.T) {
	for _, field := range []string{"actor", "root", "partition", "lifetime", "operation", "kind", "command", "reservation", "phase", "audience", "namespace", "store", "task", "task-generation", "run", "attempt", "dispatched", "placement", "predecessor", "execution", "fingerprint", "generation", "binding", "revision", "mode", "drain", "version"} {
		t.Run(field, func(t *testing.T) {
			p, trust, _, _ := referenceFixture(t)
			switch field {
			case "audience":
				p.Operation.Scope.Audience = "other"
			case "namespace":
				p.Operation.Scope.ProviderNamespace = "other"
			case "store":
				p.Operation.Scope.StoreID = "other"
			case "task":
				p.Operation.Scope.TaskRef = "other"
			case "task-generation":
				p.Operation.Scope.TaskGeneration = "2"
			case "run":
				p.Operation.Run.RunID = "other"
			case "attempt":
				p.Operation.Run.Attempt = 2
			case "dispatched":
				p.Operation.Run.DispatchedAt = p.Operation.Run.DispatchedAt.Add(time.Second)
			case "placement":
				p.Operation.Run.Placement = "pool"
			case "predecessor":
				p.Operation.Run.PredecessorRunID = "previous"
			case "execution":
				p.Operation.ExecutionID = "other"
			case "fingerprint":
				p.Operation.LeaseFingerprint = strings.Repeat("b", 64)
			case "generation":
				p.Operation.LeaseGeneration = "2"
			case "binding":
				p.Operation.BindingID = "other"
			case "revision":
				p.Operation.BindingRevision = 2
			case "mode":
				p.Operation.Mode = "active"
			case "drain":
				p.Operation.DrainID = strings.Repeat("d", 64)
			case "version":
				p.Operation.Version = 3
			case "actor":
				p.Operation.ActorID = "other"
			case "root":
				p.Operation.Scope.SourceRoot = "/other"
			case "partition":
				p.Operation.Scope.ProviderPartition = "other"
			case "lifetime":
				p.Operation.Scope.TaskLifetime = "other"
			case "operation":
				p.Operation.OperationID = "other"
			case "kind":
				p.Operation.Kind = "activate"
			case "command":
				p.Operation.Command = json.RawMessage(`{"message":"other"}`)
			case "reservation":
				p.Operation.ReservationID = "other"
			case "phase":
				p.Operation.BindingPhase = "held"
			}
			if _, err := AuthenticateAdhocEffectReference(p, trust); err == nil {
				t.Fatal("changed authenticated request admitted")
			}
		})
	}
}

func TestAdhocReferenceCrossLease(t *testing.T) {
	p, trust, key, _ := referenceFixture(t)
	p.Reference.Claims.LeaseGeneration = "2"
	p.Operation.LeaseGeneration = "2"
	digest, err := AdhocOperationDigest(p.Operation)
	if err != nil {
		t.Fatal(err)
	}
	p.Reference.Claims.RequestDigest = digest
	p.Reference, err = SignAdhocEffectReference(p.Reference.Claims, key)
	if err != nil {
		t.Fatal(err)
	}
	trust.LeaseFingerprint = p.Operation.LeaseFingerprint
	trust.LeaseGeneration = "1"
	_, err = AuthenticateAdhocEffectReference(p, trust)
	expectReferenceKind(t, err, "adhoc_reference_cross_lease")
}

func TestAdhocReferenceRetryRechecksSkewBounds(t *testing.T) {
	p, trust, _, now := referenceFixture(t)
	v, err := AuthenticateAdhocEffectReference(p, trust)
	if err != nil {
		t.Fatal(err)
	}
	if err = v.FirstUseAt(now, time.Millisecond); err != nil {
		t.Fatal(err)
	}
	expectReferenceKind(t, v.FirstUseAt(p.Reference.Claims.AdmitUntil.Add(-time.Millisecond), time.Millisecond), "adhoc_reference_expired")
	expectReferenceKind(t, v.FirstUseAt(now.Add(-2*time.Second), time.Millisecond), "adhoc_reference_expired")
}

func TestAdhocReferenceClosedDecode(t *testing.T) {
	p, _, _, _ := referenceFixture(t)
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = DecodeAdhocEffectParams(raw); err != nil {
		t.Fatal(err)
	}
	for _, changed := range []string{strings.Replace(string(raw), `,"predecessor_run_id":""`, ``, 1), strings.Replace(string(raw), `,"drain_id":""`, ``, 1), strings.Replace(string(raw), `"version":2,`, ``, 1), strings.Replace(string(raw), `"command":{}`, `"command":null`, 1), strings.Replace(string(raw), `"operation":{`, `"operation":{"unknown":1,`, 1)} {
		if _, err = DecodeAdhocEffectParams([]byte(changed)); err == nil {
			t.Fatal("nonclosed reference shape admitted")
		}
	}
}

func TestAdhocReferenceStageWitness(t *testing.T) {
	p, _, _, _ := referenceFixture(t)
	p.Operation.Kind = "artifact"
	p.Operation.Mode = "active"
	p.Operation.BindingPhase = "active"
	p.Operation.Stage = &AdhocStageWitness{Version: 1}
	if _, err := AdhocOperationDigest(p.Operation); err == nil {
		t.Fatal("unbound reviewer witness accepted")
	}
}

func TestAdhocReferenceCancelAuthentication(t *testing.T) {
	p, trust, key, now := referenceFixture(t)
	claims, err := NewAdhocCancelClaims(p.Reference, "cancellation", now, now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	cancel, err := SignAdhocCancellation(claims, p.Reference, key)
	if err != nil {
		t.Fatal(err)
	}
	v, err := AuthenticateAdhocCancellation(cancel, trust)
	if err != nil {
		t.Fatal(err)
	}
	if err = v.FirstUseAt(now, 0); err != nil {
		t.Fatal(err)
	}
	cancel.Claims.ReferenceID = "other"
	if _, err = AuthenticateAdhocCancellation(cancel, trust); err == nil {
		t.Fatal("cancellation target substitution accepted")
	}
}

func TestAdhocReferenceHistoricalReceipt(t *testing.T) {
	p, _, _, _ := referenceFixture(t)
	r, err := NewAdhocEffectReceipt(p, "reserved", "")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(AdhocEffectResult{Version: 2, Historical: true, Receipt: r})
	if err != nil {
		t.Fatal(err)
	}
	result, err := DecodeAdhocEffectResult(raw, p)
	if err != nil || !result.Historical {
		t.Fatalf("exact historical receipt: %v", err)
	}
	r.ReferenceID = "foreign"
	raw, err = json.Marshal(AdhocEffectResult{Version: 2, Historical: true, Receipt: r})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = DecodeAdhocEffectResult(raw, p); err == nil {
		t.Fatal("foreign receipt acknowledged")
	}
}

func TestAdhocReferenceReservationBinding(t *testing.T) {
	for _, field := range []string{"issuer", "epoch", "scope", "run", "attempt", "execution", "fingerprint", "generation", "binding", "reservation", "actor"} {
		t.Run(field, func(t *testing.T) {
			p, _, _, _ := referenceFixture(t)
			a := p.Reference.Claims
			b := a
			if err := MatchAdhocReservation(a, b); err != nil {
				t.Fatal(err)
			}
			switch field {
			case "issuer":
				b.IssuerID = "other"
			case "epoch":
				b.IssuerEpoch = "other"
			case "scope":
				b.TaskLifetime = "other"
			case "run":
				b.Run.RunID = "other"
			case "attempt":
				b.Run.Attempt++
			case "execution":
				b.ExecutionID = "other"
			case "fingerprint":
				b.LeaseFingerprint = strings.Repeat("b", 64)
			case "generation":
				b.LeaseGeneration = "2"
			case "binding":
				b.BindingID = "other"
			case "reservation":
				b.ReservationID = "other"
			case "actor":
				b.ActorID = "other"
			}
			expectReferenceKind(t, MatchAdhocReservation(a, b), "adhoc_reference_cross_lease")
		})
	}
}

func TestAdhocReferenceIssuerRejectsInvalidUTF8(t *testing.T) {
	for _, field := range []string{"source-root", "actor"} {
		t.Run(field, func(t *testing.T) {
			p, _, _, _ := referenceFixture(t)
			invalid := string([]byte{'x', 0xff})
			if field == "source-root" {
				p.Operation.Scope.SourceRoot = "/" + invalid
			} else {
				p.Operation.ActorID = invalid
			}
			if _, err := AdhocOperationDigest(p.Operation); err == nil {
				t.Fatal("issuer normalized invalid UTF-8 into a different authenticated identity")
			}
		})
	}
}

func TestAdhocReferenceProviderPartitionWire(t *testing.T) {
	p, _, _, _ := referenceFixture(t)
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"provider_partition"`) {
		t.Fatal("missing provider_partition scope binding")
	}
	legacy := strings.ReplaceAll(string(raw), `"provider_partition"`, `"tenant_id"`)
	if _, err := DecodeAdhocEffectParams([]byte(legacy)); err == nil {
		t.Fatal("legacy scope key accepted")
	}
}

func TestAdhocReferenceValiditySkewBoundaries(t *testing.T) {
	testAdhocValiditySkewBoundaries(t, referenceValidityFirstUse)
}

func TestAdhocReferenceFreshFirstUseWithClockError(t *testing.T) {
	testAdhocFreshFirstUseWithClockError(t, referenceValidityFirstUse)
}

func TestAdhocReferenceValidityDefensiveInputs(t *testing.T) {
	testAdhocValidityDefensiveInputs(t, referenceValidityFirstUse)
}

func TestAdhocReferenceValidityZeroSkew(t *testing.T) {
	testAdhocValidityZeroSkew(t, referenceValidityFirstUse)
}

func referenceValidityFirstUse(t *testing.T, issuedAt, before, until time.Time) adhocFirstUse {
	t.Helper()
	p, trust, _ := signedAdhocValidityFixture(t, issuedAt, before, until)
	v, err := AuthenticateAdhocEffectReference(p, trust)
	if err != nil {
		t.Fatal("authenticate effect fixture:", err)
	}
	return v.FirstUseAt
}

type adhocFirstUse func(time.Time, time.Duration) error
type adhocValidityFixture func(*testing.T, time.Time, time.Time, time.Time) adhocFirstUse

func signedAdhocValidityFixture(t *testing.T, issuedAt, before, until time.Time) (AdhocEffectParams, AdhocEffectTrust, ed25519.PrivateKey) {
	t.Helper()
	p, trust, key, _ := referenceFixture(t)
	p.Reference.Claims.IssuedAt = issuedAt
	p.Reference.Claims.NotBefore = before
	p.Reference.Claims.AdmitUntil = until
	var err error
	p.Reference, err = SignAdhocEffectReference(p.Reference.Claims, key)
	if err != nil {
		t.Fatal("sign effect fixture:", err)
	}
	return p, trust, key
}

func expectAdhocFirstUse(t *testing.T, err error, allowed bool) {
	t.Helper()
	if !allowed {
		expectReferenceKind(t, err, "adhoc_reference_expired")
		return
	}
	if err != nil {
		var pe *transport.ProtocolError
		if errors.As(err, &pe) {
			t.Fatalf("first-use admission: got %s (%v), want admitted", pe.ErrorKind(), err)
		}
		t.Fatalf("first-use admission: got %v, want admitted", err)
	}
}

func testAdhocFreshFirstUseWithClockError(t *testing.T, fixture adhocValidityFixture) {
	t.Helper()
	_, _, _, issuedAt := referenceFixture(t)
	firstUse := fixture(t, issuedAt, issuedAt.Add(-2*time.Millisecond), issuedAt.Add(time.Minute))
	for _, tc := range []struct {
		name string
		skew time.Duration
	}{
		{"one-second", time.Second},
		{"production-bound", time.Second + time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			expectAdhocFirstUse(t, firstUse(issuedAt.Add(300*time.Millisecond), tc.skew), true)
		})
	}
}

func testAdhocValiditySkewBoundaries(t *testing.T, fixture adhocValidityFixture) {
	t.Helper()
	p, _, _, issuedAt := referenceFixture(t)
	before, until := p.Reference.Claims.NotBefore, p.Reference.Claims.AdmitUntil
	firstUse := fixture(t, issuedAt, before, until)
	skew := time.Millisecond
	for _, tc := range []struct {
		name    string
		now     time.Time
		allowed bool
	}{
		{"lower-bound-too-early", before.Add(-skew - time.Nanosecond), false},
		{"lower-bound-equality", before.Add(-skew), true},
		{"not-before-with-uncertainty", before, true},
		{"lower-bound-within-tolerance", before.Add(skew - time.Nanosecond), true},
		{"lower-bound-after-tolerance", before.Add(skew), true},
		{"upper-bound-certain", until.Add(-skew - time.Nanosecond), true},
		{"upper-bound-equality", until.Add(-skew), false},
		{"just-before-expiry-with-uncertainty", until.Add(-time.Nanosecond), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			expectAdhocFirstUse(t, firstUse(tc.now, skew), tc.allowed)
		})
	}
}

func testAdhocValidityZeroSkew(t *testing.T, fixture adhocValidityFixture) {
	t.Helper()
	p, _, _, issuedAt := referenceFixture(t)
	before, until := p.Reference.Claims.NotBefore, p.Reference.Claims.AdmitUntil
	firstUse := fixture(t, issuedAt, before, until)
	for _, tc := range []struct {
		name    string
		now     time.Time
		allowed bool
	}{
		{"before-lower", before.Add(-time.Nanosecond), false},
		{"at-lower", before, true},
		{"before-upper", until.Add(-time.Nanosecond), true},
		{"at-upper", until, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			expectAdhocFirstUse(t, firstUse(tc.now, 0), tc.allowed)
		})
	}
}

func testAdhocValidityDefensiveInputs(t *testing.T, fixture adhocValidityFixture) {
	t.Helper()
	_, _, _, issuedAt := referenceFixture(t)
	zero := time.Time{}
	// Straddle zero to isolate IsZero; widen both bounds for the hour-limit
	// controls so neither the old nor the corrected lower check masks that guard.
	for _, tc := range []struct {
		name                         string
		issuedAt, before, until, now time.Time
		skew                         time.Duration
		allowed                      bool
	}{
		{"zero-now", zero.Add(-time.Second), zero.Add(-2 * time.Second), zero.Add(2 * time.Second), zero, 0, false},
		{"negative-skew", issuedAt, issuedAt.Add(-2 * time.Millisecond), issuedAt.Add(time.Minute), issuedAt.Add(300 * time.Millisecond), -time.Nanosecond, false},
		{"excessive-skew", issuedAt, issuedAt.Add(-2 * time.Hour), issuedAt.Add(2 * time.Hour), issuedAt.Add(300 * time.Millisecond), time.Hour + time.Nanosecond, false},
		{"one-hour-allowed", issuedAt, issuedAt.Add(-2 * time.Hour), issuedAt.Add(2 * time.Hour), issuedAt.Add(300 * time.Millisecond), time.Hour, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			firstUse := fixture(t, tc.issuedAt, tc.before, tc.until)
			expectAdhocFirstUse(t, firstUse(tc.now, tc.skew), tc.allowed)
		})
	}
}

func TestSignedFreshLaunch(t *testing.T) {
	p, trust, key, _ := referenceFixture(t)
	claims := p.Reference.Claims
	claims.Kind, claims.Mode, claims.BindingPhase = "artifact", "active", "active"
	claims.Stage = &AdhocStageWitness{Version: 2, ProofKind: "fresh_process", LaunchNonce: uuid.NewString()}
	ref, err := SignAdhocEffectReference(claims, key)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = authenticateAdhocReference(ref, trust); err != nil {
		t.Fatal(err)
	}
	ref.Claims.Stage.LaunchNonce = uuid.NewString()
	if _, err = authenticateAdhocReference(ref, trust); err == nil {
		t.Fatal("tampered launch authenticated")
	}
}

func TestAdhocReferenceRefusalCarriesStrictRuleAndPath(t *testing.T) {
	const sentinel = "sentinel-gate-value-never-in-refusal"
	p, trust, _, _ := referenceFixture(t)
	gate, err := json.Marshal(executor.GateEvaluationRecord{TaskID: "task", SchemaVersion: 1, GateReason: "ok"})
	if err != nil {
		t.Fatal(err)
	}
	var gateObject map[string]json.RawMessage
	if err = json.Unmarshal(gate, &gateObject); err != nil {
		t.Fatal(err)
	}
	gateObject["future_gate_field"] = json.RawMessage(`"` + sentinel + `"`)
	gate, err = json.Marshal(gateObject)
	if err != nil {
		t.Fatal(err)
	}
	command := map[string]json.RawMessage{"message": json.RawMessage(`"` + sentinel + `"`), "gate": gate}
	commandRaw, err := json.Marshal(command)
	if err != nil {
		t.Fatal(err)
	}
	p.Operation.Command = commandRaw
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	_, err = DecodeAdhocEffectParams(raw)
	var pe *transport.ProtocolError
	if !errors.As(err, &pe) || pe.ErrorKind() != "adhoc_reference_invalid" {
		t.Fatalf("strict command refusal: got %v want adhoc_reference_invalid", err)
	}
	if pe.Details["rule"] != "unknown_field" || pe.Details["path"] != "$.gate.future_gate_field" {
		t.Fatalf("strict refusal details: got %+v want rule=unknown_field path=$.gate.future_gate_field", pe.Details)
	}
	serialized, marshalErr := json.Marshal(pe)
	if marshalErr != nil {
		t.Fatal(marshalErr)
	}
	for _, secret := range []string{sentinel, p.Reference.Claims.ReferenceID, p.Reference.Signature} {
		if strings.Contains(string(serialized), secret) || strings.Contains(pe.Error(), secret) {
			t.Fatalf("refusal leaked %q: %s", secret, serialized)
		}
	}
	untrusted := AdhocReferenceFailure("adhoc_reference_invalid")
	untrusted.Details["rule"] = pe.Details["rule"]
	untrusted.Details["path"] = pe.Details["path"]
	untrusted.Details["value"] = sentinel
	untrusted.Details["token"] = sentinel
	untrusted.Details["signature"] = p.Reference.Signature
	redacted := RedactAdhocProviderError(untrusted)
	var redactedPE *transport.ProtocolError
	if !errors.As(redacted, &redactedPE) || redactedPE.ErrorKind() != "adhoc_reference_invalid" ||
		redactedPE.Details["rule"] != "unknown_field" || redactedPE.Details["path"] != "$.gate.future_gate_field" {
		t.Fatalf("redacted strict refusal: got %+v", redacted)
	}
	redactedJSON, err := json.Marshal(redactedPE)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{sentinel, p.Reference.Claims.ReferenceID, p.Reference.Signature} {
		if strings.Contains(string(redactedJSON), secret) || strings.Contains(redacted.Error(), secret) {
			t.Fatalf("redacted refusal leaked %q: %s", secret, redactedJSON)
		}
	}

	// An older wire schema without reviewed_head reports the exact legacy gate
	// path; the command-relative detail is carried without the field value.
	t.Run("legacy_reviewed_head_gate_field", func(t *testing.T) {
		type legacyGateEvaluationRecord struct {
			TaskID        string `json:"task_id"`
			SchemaVersion int    `json:"schema_version"`
		}
		type legacyTaskAdhocCommand struct {
			Gate *legacyGateEvaluationRecord `json:"gate,omitempty"`
		}
		legacyRaw := json.RawMessage(`{"gate":{"task_id":"task","schema_version":1,"reviewed_head":"` + sentinel + `"}}`)
		rule, path, ok := strictDecodeDetail(legacyRaw, &legacyTaskAdhocCommand{})
		if !ok || rule != "unknown_field" || path != "$.gate.reviewed_head" {
			t.Fatalf("legacy strict detail: got rule=%q path=%q ok=%v", rule, path, ok)
		}
		refusal := adhocReferenceInvalid(adhocCommandStrictInvalid(rule, path))
		if refusal.ErrorKind() != "adhoc_reference_invalid" || refusal.Details["rule"] != "unknown_field" || refusal.Details["path"] != "$.gate.reviewed_head" {
			t.Fatalf("legacy strict refusal: got %+v want adhoc_reference_invalid rule=unknown_field path=$.gate.reviewed_head", refusal.Details)
		}
		rawRefusal, marshalErr := json.Marshal(refusal)
		if marshalErr != nil {
			t.Fatal(marshalErr)
		}
		if strings.Contains(string(rawRefusal), sentinel) || strings.Contains(refusal.Error(), sentinel) {
			t.Fatalf("legacy refusal leaked field value: %s", rawRefusal)
		}
		for _, secret := range []string{p.Reference.Claims.ReferenceID, p.Reference.Signature} {
			if strings.Contains(string(rawRefusal), secret) || strings.Contains(refusal.Error(), secret) {
				t.Fatalf("legacy refusal leaked %q: %s", secret, rawRefusal)
			}
		}
	})

	// An unknown key in the envelope, outside the command, is a bare refusal:
	// no strict rule, no path, and the key's name never enters the rendering.
	t.Run("unknown_envelope_key", func(t *testing.T) {
		envelope := struct {
			Operation      AdhocEffectOperation `json:"operation"`
			Reference      AdhocEffectReference `json:"reference"`
			EnvelopeSecret json.RawMessage      `json:"envelope_private_key"`
		}{p.Operation, p.Reference, json.RawMessage(`true`)}
		envelopeRaw, marshalErr := json.Marshal(envelope)
		if marshalErr != nil {
			t.Fatal(marshalErr)
		}
		_, envelopeErr := DecodeAdhocEffectParams(envelopeRaw)
		var envelopePE *transport.ProtocolError
		if !errors.As(envelopeErr, &envelopePE) || envelopePE.ErrorKind() != "adhoc_reference_invalid" {
			t.Fatalf("envelope refusal: got %v", envelopeErr)
		}
		if _, ok := envelopePE.Details["rule"]; ok {
			t.Fatalf("envelope refusal carried strict rule: %+v", envelopePE.Details)
		}
		if _, ok := envelopePE.Details["path"]; ok {
			t.Fatalf("envelope refusal carried strict path: %+v", envelopePE.Details)
		}
		rendered, marshalErr := json.Marshal(envelopePE)
		if marshalErr != nil {
			t.Fatal(marshalErr)
		}
		if strings.Contains(string(rendered), "envelope_private_key") {
			t.Fatalf("envelope refusal leaked the unknown key: %s", rendered)
		}
	})

	// Redaction validates untrusted metadata: only a known jsonstrict rule and a
	// well-formed, bounded path survive; every other detail is dropped.
	t.Run("redaction_validation", func(t *testing.T) {
		for _, tc := range []struct {
			name, rule, path   string
			extra              bool
			wantRule, wantPath string
		}{
			{name: "valid", rule: "unknown_field", path: "$.gate.reviewed_head", wantRule: "unknown_field", wantPath: "$.gate.reviewed_head"},
			{name: "unknown_rule", rule: "value=" + sentinel, path: "$.gate.reviewed_head"},
			{name: "overlong_path", rule: "unknown_field", path: "$." + strings.Repeat("a", 300)},
			{name: "malformed_path", rule: "unknown_field", path: "gate.reviewed_head"},
			{name: "extra_keys", rule: "unknown_field", path: "$.gate.reviewed_head", extra: true, wantRule: "unknown_field", wantPath: "$.gate.reviewed_head"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				untrusted := AdhocReferenceFailure("adhoc_reference_invalid")
				untrusted.Details["rule"] = tc.rule
				untrusted.Details["path"] = tc.path
				if tc.extra {
					untrusted.Details["value"] = sentinel
					untrusted.Details["token"] = sentinel
					untrusted.Details["signature"] = p.Reference.Signature
				}
				redacted := RedactAdhocProviderError(untrusted)
				var pe *transport.ProtocolError
				if !errors.As(redacted, &pe) || pe.ErrorKind() != "adhoc_reference_invalid" {
					t.Fatalf("redacted refusal: got %v", redacted)
				}
				gotRule, _ := pe.Details["rule"].(string)
				gotPath, _ := pe.Details["path"].(string)
				if gotRule != tc.wantRule || gotPath != tc.wantPath {
					t.Fatalf("redacted details: got rule=%q path=%q want rule=%q path=%q", gotRule, gotPath, tc.wantRule, tc.wantPath)
				}
				rendered, marshalErr := json.Marshal(pe)
				if marshalErr != nil {
					t.Fatal(marshalErr)
				}
				for _, secret := range []string{sentinel, p.Reference.Claims.ReferenceID, p.Reference.Signature} {
					if strings.Contains(string(rendered), secret) || strings.Contains(pe.Error(), secret) {
						t.Fatalf("redacted refusal leaked %q: %s", secret, rendered)
					}
				}
			})
		}
	})

	// Signature failure keeps its kind and carries no strict detail.
	p, _, _, _ = referenceFixture(t)
	p.Reference.Signature = "invalid-signature"
	_, err = DecodeAdhocEffectParams(mustJSON(t, p))
	expectReferenceKind(t, err, "adhoc_reference_invalid")
	var sigPE *transport.ProtocolError
	if !errors.As(err, &sigPE) {
		t.Fatal(err)
	}
	if _, ok := sigPE.Details["rule"]; ok {
		t.Fatalf("signature refusal carried strict rule: %+v", sigPE.Details)
	}
	if _, ok := sigPE.Details["path"]; ok {
		t.Fatalf("signature refusal carried strict path: %+v", sigPE.Details)
	}

	// Scope failure keeps its kind and carries no strict detail.
	p, trust, _, _ = referenceFixture(t)
	trust.Scope.SourceRoot = "/other"
	_, err = AuthenticateAdhocEffectReference(p, trust)
	expectReferenceKind(t, err, "adhoc_reference_scope_mismatch")
	var scopePE *transport.ProtocolError
	if !errors.As(err, &scopePE) {
		t.Fatal(err)
	}
	if _, ok := scopePE.Details["rule"]; ok {
		t.Fatalf("scope refusal carried strict rule: %+v", scopePE.Details)
	}
	if _, ok := scopePE.Details["path"]; ok {
		t.Fatalf("scope refusal carried strict path: %+v", scopePE.Details)
	}
}

func mustJSON(t *testing.T, value any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
