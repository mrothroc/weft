package embeddedstorage

import (
	"context"
	"errors"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
)

// lateAttemptsStore answers the first attempts read (the router's path choice)
// with no rows, or with firstErr, and every later read (the gate's own read)
// from the real store. It models attempt rows that become visible between the
// router choosing the version 1 path and the deploy gate reading them again.
type lateAttemptsStore struct {
	*countingStore
	reads    int
	firstErr error
}

func (s *lateAttemptsStore) LatestReleaseReviewAttempts(ctx context.Context, releaseID string) ([]model.ReleaseReviewAttempt, error) {
	s.reads++
	if s.reads == 1 {
		return nil, s.firstErr
	}
	return s.countingStore.LatestReleaseReviewAttempts(ctx, releaseID)
}

func runLateAttemptsDeploy(t *testing.T, f v2DeployFixture, store *lateAttemptsStore, viaService bool) error {
	t.Helper()
	ctx := fixtureReviewContext(t, embeddedV2Provider)
	if !viaService {
		_, err := handleUpdateRelease(store)(ctx, f.params)
		return err
	}
	svc := service.NewReleaseService(store)
	svc.SetTransitionGate(func(ctx context.Context, id, from, to string, in service.ReleaseTransitionIntent) error {
		return RunReleaseTransitionGate(ctx, store, id, from, to, in)
	})
	svc.SetDeferralUpdate(func(ctx context.Context, id string, update model.UpdateRelease, in service.ReleaseTransitionIntent) (*model.Release, error) {
		return UpdateReleaseWithDeferrals(ctx, store, id, update, in)
	})
	deployed := string(model.ReleaseStatusDeployed)
	_, err := svc.Update(ctx, f.release, model.UpdateRelease{Status: &deployed})
	return err
}

// TestReleaseDeployRefusesWhenAttemptsAppearAfterPathChoice proves the version
// 1 path never deploys a release whose deploy gate saw per-reviewer attempt
// rows: the version 2 decision would be dropped, so the deploy refuses with no
// status change and no decision row. A transient router read error refuses at
// the router itself, before any gate runs.
func TestReleaseDeployRefusesWhenAttemptsAppearAfterPathChoice(t *testing.T) {
	for _, tc := range []struct {
		name     string
		firstErr error
		want     string
	}{
		{"late rows", nil, "appeared after the deploy path was chosen"},
		{"transient router read error", errors.New("transient attempts read failure"), "could not read per-reviewer release review attempts"},
	} {
		for _, viaService := range []bool{false, true} {
			name := tc.name + "/handler"
			if viaService {
				name = tc.name + "/service"
			}
			t.Run(name, func(t *testing.T) {
				f := newV2DeployFixture(t)
				store := &lateAttemptsStore{countingStore: &countingStore{Store: f.store}, firstErr: tc.firstErr}
				err := runLateAttemptsDeploy(t, f, store, viaService)
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("deploy error = %v, want a refusal containing %q", err, tc.want)
				}
				if status := releaseStatus(t, f); status != string(model.ReleaseStatusInProgress) {
					t.Fatalf("release status = %q, want in_progress", status)
				}
				if count := decisionRowCount(t, f); count != 0 {
					t.Fatalf("release review decisions = %d, want none", count)
				}
			})
		}
	}
}
