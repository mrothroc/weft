package service

import (
	"context"
	"errors"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

// strPtr returns a pointer to s (test helper for UpdateRelease fields).
func strPtr(s string) *string { return &s }

// inProgressReleaseStore returns a mockReleaseStore whose GetRelease reports
// an in_progress release and records calls.
func inProgressReleaseStore(getCalls, updateCalls *int) *mockReleaseStore {
	return &mockReleaseStore{
		getFn: func(_ context.Context, id string) (*model.Release, error) {
			*getCalls++
			return &model.Release{ID: id, Status: string(model.ReleaseStatusInProgress)}, nil
		},
		updateFn: func(_ context.Context, id string, p model.UpdateRelease) (*model.Release, error) {
			*updateCalls++
			status := string(model.ReleaseStatusInProgress)
			if p.Status != nil {
				status = *p.Status
			}
			return &model.Release{ID: id, Status: status}, nil
		},
	}
}

// TestReleaseUpdateBareForceDeployRejected is the fail-closed proof at the
// service boundary: bare Force=true intent on an in_progress->deployed
// transition is rejected BEFORE storage is touched, exactly mirroring the
// storage-handler gate's bare-force rule.
func TestReleaseUpdateBareForceDeployRejected(t *testing.T) {
	var getCalls, updateCalls int
	svc := NewReleaseService(inProgressReleaseStore(&getCalls, &updateCalls))

	_, err := svc.Update(context.Background(), "rel-1",
		model.UpdateRelease{Status: strPtr(string(model.ReleaseStatusDeployed))},
		WithTransitionIntent(ReleaseTransitionIntent{Force: true}),
	)
	if err == nil {
		t.Fatal("bare force in_progress->deployed must be rejected, got nil error")
	}
	if !errors.Is(err, model.ErrForbidden) {
		t.Fatalf("error = %v, want wrapping model.ErrForbidden", err)
	}
	if updateCalls != 0 {
		t.Fatalf("UpdateRelease called %d times, want 0 (fail-closed before storage)", updateCalls)
	}
}

// TestReleaseUpdateExplicitSkipIntentPassesThrough verifies that an explicit
// AllowSkipCodeReview intent (the documented operator escape hatch) is NOT
// blocked by the service-boundary fail-closed rule.
func TestReleaseUpdateExplicitSkipIntentPassesThrough(t *testing.T) {
	var getCalls, updateCalls int
	svc := NewReleaseService(inProgressReleaseStore(&getCalls, &updateCalls))

	rel, err := svc.Update(context.Background(), "rel-1",
		model.UpdateRelease{Status: strPtr(string(model.ReleaseStatusDeployed))},
		WithTransitionIntent(ReleaseTransitionIntent{
			Force:               true,
			AllowSkipCodeReview: true,
			Operator:            "op-1",
			Reason:              "test escape hatch",
		}),
	)
	if err != nil {
		t.Fatalf("explicit skip intent rejected: %v", err)
	}
	if rel == nil || rel.Status != string(model.ReleaseStatusDeployed) {
		t.Fatalf("release = %+v, want deployed", rel)
	}
	if updateCalls != 1 {
		t.Fatalf("UpdateRelease called %d times, want 1", updateCalls)
	}
}

// TestReleaseUpdateZeroIntentIsByteEquivalent pins the normal path: an Update
// with no options performs NO extra GetRelease read and delegates straight to
// storage, exactly as before the option was introduced.
func TestReleaseUpdateZeroIntentIsByteEquivalent(t *testing.T) {
	var getCalls, updateCalls int
	svc := NewReleaseService(inProgressReleaseStore(&getCalls, &updateCalls))

	_, err := svc.Update(context.Background(), "rel-1",
		model.UpdateRelease{Status: strPtr(string(model.ReleaseStatusDeployed))})
	if err != nil {
		t.Fatalf("zero-intent update failed: %v", err)
	}
	if getCalls != 0 {
		t.Fatalf("GetRelease called %d times, want 0 (no extra read on the normal path)", getCalls)
	}
	if updateCalls != 1 {
		t.Fatalf("UpdateRelease called %d times, want 1", updateCalls)
	}
}

// TestReleaseUpdateForceOnNonDeployTransitionAllowed scopes the fail-closed
// rule: Force on a transition other than in_progress->deployed is not the
// bare-force-deploy shape and passes through.
func TestReleaseUpdateForceOnNonDeployTransitionAllowed(t *testing.T) {
	var getCalls, updateCalls int
	svc := NewReleaseService(inProgressReleaseStore(&getCalls, &updateCalls))

	_, err := svc.Update(context.Background(), "rel-1",
		model.UpdateRelease{Status: strPtr(string(model.ReleaseStatusPlanned))},
		WithTransitionIntent(ReleaseTransitionIntent{Force: true}),
	)
	if err != nil {
		t.Fatalf("force on in_progress->planned rejected: %v", err)
	}
	if updateCalls != 1 {
		t.Fatalf("UpdateRelease called %d times, want 1", updateCalls)
	}
}

// TestReleaseUpdateIntentOnUnchangedStatusSkipsEnforcement mirrors the
// storage handler: when the requested status equals the current status, no
// transition occurs and the intent imposes nothing.
func TestReleaseUpdateIntentOnUnchangedStatusSkipsEnforcement(t *testing.T) {
	var getCalls, updateCalls int
	svc := NewReleaseService(inProgressReleaseStore(&getCalls, &updateCalls))

	_, err := svc.Update(context.Background(), "rel-1",
		model.UpdateRelease{Status: strPtr(string(model.ReleaseStatusInProgress))},
		WithTransitionIntent(ReleaseTransitionIntent{Force: true}),
	)
	if err != nil {
		t.Fatalf("same-status update with intent failed: %v", err)
	}
	if updateCalls != 1 {
		t.Fatalf("UpdateRelease called %d times, want 1", updateCalls)
	}
}

// TestBareForceDeployRejectedPredicate pins the shared predicate both
// boundaries (service + storage-protocol handler) consume.
func TestBareForceDeployRejectedPredicate(t *testing.T) {
	cases := []struct {
		name   string
		intent ReleaseTransitionIntent
		from   string
		to     string
		want   bool
	}{
		{"bare force deploy", ReleaseTransitionIntent{Force: true}, "in_progress", "deployed", true},
		{"force with explicit skip", ReleaseTransitionIntent{Force: true, AllowSkipCodeReview: true}, "in_progress", "deployed", false},
		{"no force", ReleaseTransitionIntent{}, "in_progress", "deployed", false},
		{"force elsewhere", ReleaseTransitionIntent{Force: true}, "planned", "in_progress", false},
		{"skip without force still allowed", ReleaseTransitionIntent{AllowSkipCodeReview: true}, "in_progress", "deployed", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.intent.BareForceDeployRejected(tc.from, tc.to); got != tc.want {
				t.Fatalf("BareForceDeployRejected(%q,%q) = %v, want %v", tc.from, tc.to, got, tc.want)
			}
		})
	}
}

// TestReleaseTransitionIntentIsZero pins zero-value semantics ("no operator
// intent") that both the tool layers and the service rely on.
func TestReleaseTransitionIntentIsZero(t *testing.T) {
	if !(ReleaseTransitionIntent{}).IsZero() {
		t.Fatal("zero value must report IsZero")
	}
	if (ReleaseTransitionIntent{Operator: "x"}).IsZero() {
		t.Fatal("non-zero value must not report IsZero")
	}
}
