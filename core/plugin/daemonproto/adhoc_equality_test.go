package daemonproto

import (
	"crypto/ed25519"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func monotonicAdhocReferenceFixture(t *testing.T) (AdhocEffectParams, ed25519.PrivateKey, time.Time) {
	t.Helper()
	// These tests are serial. Capture a UTC instant without UTC(), which would
	// strip its monotonic reading, and restore the process location immediately.
	now := func() time.Time {
		previous := time.Local
		time.Local = time.UTC
		defer func() { time.Local = previous }()
		return time.Now()
	}()
	// Time.String reports a monotonic reading as " m=".
	if !strings.Contains(now.String(), " m=") {
		t.Fatal("fixture lacks a monotonic reading")
	}
	p, trust, key, _ := referenceFixture(t)
	p.Operation.Run.DispatchedAt = now
	p.Reference.Claims.Run = p.Operation.Run
	p.Reference.Claims.IssuedAt = now
	p.Reference.Claims.NotBefore = now.Add(-time.Second)
	p.Reference.Claims.AdmitUntil = now.Add(time.Minute)
	digest, err := AdhocOperationDigest(p.Operation)
	if err != nil {
		t.Fatal(err)
	}
	p.Reference.Claims.RequestDigest = digest
	p.Reference, err = SignAdhocEffectReference(p.Reference.Claims, key)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := AuthenticateAdhocEffectReference(p, trust); err != nil {
		t.Fatal(err)
	}
	return p, key, now
}

func TestAdhocReferenceCancellationTombstoneMonotonicRoundTrip(t *testing.T) {
	p, key, now := monotonicAdhocReferenceFixture(t)
	claims, err := NewAdhocCancelClaims(p.Reference, "cancellation", now, now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	control, err := SignAdhocCancellation(claims, p.Reference, key)
	if err != nil {
		t.Fatal(err)
	}
	tombstone, err := NewAdhocCancellationTombstone(control, now)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(tombstone)
	if err != nil {
		t.Fatal(err)
	}
	var decoded AdhocCancellationTombstone
	if err := DecodeClosed(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	// Go equality must differ while the serialized instants remain identical.
	if tombstone == decoded || !tombstone.CancelledAt.Equal(decoded.CancelledAt) || !tombstone.Run.DispatchedAt.Equal(decoded.Run.DispatchedAt) {
		t.Fatal("fixture did not lose only in-memory clock representation")
	}
	result := AdhocCancelResult{Version: 2, Receipt: AdhocCancelReceipt{Version: 1, IssuerID: claims.IssuerID, ReferenceID: claims.ReferenceID, ReferenceClaimsDigest: claims.ReferenceClaimsDigest, OperationID: claims.OperationID, RequestDigest: claims.RequestDigest, CancellationID: claims.CancellationID, Outcome: "cancelled", Receipt: raw}}
	response, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DecodeAdhocCancelResult(response, control); err != nil {
		t.Fatalf("equivalent decoded tombstone refused: %v", err)
	}
	decoded.Run.DispatchedAt = decoded.Run.DispatchedAt.Add(time.Nanosecond)
	result.Receipt.Receipt, err = json.Marshal(decoded)
	if err != nil {
		t.Fatal(err)
	}
	response, err = json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DecodeAdhocCancelResult(response, control); err == nil {
		t.Fatal("different dispatched instant accepted")
	}
}

func TestAdhocReferenceReservationMonotonicRoundTrip(t *testing.T) {
	p, _, _ := monotonicAdhocReferenceFixture(t)
	current := p.Reference.Claims
	raw, err := json.Marshal(current)
	if err != nil {
		t.Fatal(err)
	}
	var decoded AdhocEffectClaims
	if err := DecodeClosed(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if current.Run == decoded.Run {
		t.Fatal("fixture did not lose the monotonic reading")
	}
	if err := MatchAdhocReservation(current, decoded); err != nil {
		t.Fatalf("equivalent decoded reservation refused: %v", err)
	}
	if err := MatchAdhocReservation(decoded, current); err != nil {
		t.Fatal(err)
	}
	for _, change := range []struct {
		name   string
		mutate func(*AdhocRunBinding)
	}{
		{"run", func(r *AdhocRunBinding) { r.RunID += "other" }},
		{"attempt", func(r *AdhocRunBinding) { r.Attempt++ }},
		{"dispatched", func(r *AdhocRunBinding) { r.DispatchedAt = r.DispatchedAt.Add(time.Nanosecond) }},
		{"placement", func(r *AdhocRunBinding) { r.Placement = "pool" }},
		{"predecessor", func(r *AdhocRunBinding) { r.PredecessorRunID = "prior" }},
	} {
		t.Run(change.name, func(t *testing.T) {
			next := decoded
			change.mutate(&next.Run)
			expectReferenceKind(t, MatchAdhocReservation(current, next), "adhoc_reference_cross_lease")
		})
	}
}
