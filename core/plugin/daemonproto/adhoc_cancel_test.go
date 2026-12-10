package daemonproto

import (
	"testing"
	"time"
)

func TestAdhocCancellationFreshFirstUseWithClockError(t *testing.T) {
	testAdhocFreshFirstUseWithClockError(t, cancellationValidityFirstUse)
}

func TestAdhocCancellationValiditySkewBoundaries(t *testing.T) {
	testAdhocValiditySkewBoundaries(t, cancellationValidityFirstUse)
}

func TestAdhocCancellationValidityDefensiveInputs(t *testing.T) {
	testAdhocValidityDefensiveInputs(t, cancellationValidityFirstUse)
}

func TestAdhocCancellationValidityZeroSkew(t *testing.T) {
	testAdhocValidityZeroSkew(t, cancellationValidityFirstUse)
}

func cancellationValidityFirstUse(t *testing.T, issuedAt, before, until time.Time) adhocFirstUse {
	t.Helper()
	p, trust, key := signedAdhocValidityFixture(t, issuedAt, before, until)
	claims, err := NewAdhocCancelClaims(p.Reference, "cancellation", issuedAt, until)
	if err != nil {
		t.Fatal("construct cancellation fixture:", err)
	}
	claims.NotBefore = before
	cancel, err := SignAdhocCancellation(claims, p.Reference, key)
	if err != nil {
		t.Fatal("sign cancellation fixture:", err)
	}
	v, err := AuthenticateAdhocCancellation(cancel, trust)
	if err != nil {
		t.Fatal("authenticate cancellation fixture:", err)
	}
	return v.FirstUseAt
}
