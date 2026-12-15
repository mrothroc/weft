package service

import (
	"context"
	"errors"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// mockReleaseStore is a test double for storage.ReleaseStore.
type mockReleaseStore struct {
	listFn           func(ctx context.Context, filter storage.ReleaseFilter) ([]model.Release, error)
	getFn            func(ctx context.Context, id string) (*model.Release, error)
	createFn         func(ctx context.Context, p model.CreateRelease) (*model.Release, error)
	updateFn         func(ctx context.Context, id string, p model.UpdateRelease) (*model.Release, error)
	deleteFn         func(ctx context.Context, id string) error
	latestAttemptsFn func(ctx context.Context, id string) ([]model.ReleaseReviewAttempt, error)
}

func (m *mockReleaseStore) ListReleases(ctx context.Context, filter storage.ReleaseFilter) ([]model.Release, error) {
	if m.listFn != nil {
		return m.listFn(ctx, filter)
	}
	return nil, nil
}

func (m *mockReleaseStore) GetRelease(ctx context.Context, id string) (*model.Release, error) {
	if m.getFn != nil {
		return m.getFn(ctx, id)
	}
	return nil, nil
}

func (m *mockReleaseStore) CreateRelease(ctx context.Context, p model.CreateRelease) (*model.Release, error) {
	if m.createFn != nil {
		return m.createFn(ctx, p)
	}
	return nil, nil
}

func (m *mockReleaseStore) UpdateRelease(ctx context.Context, id string, p model.UpdateRelease) (*model.Release, error) {
	if m.updateFn != nil {
		return m.updateFn(ctx, id, p)
	}
	return nil, nil
}

func (m *mockReleaseStore) DeleteRelease(ctx context.Context, id string) error {
	if m.deleteFn != nil {
		return m.deleteFn(ctx, id)
	}
	return nil
}

func (m *mockReleaseStore) LatestReleaseReviewAttempts(ctx context.Context, id string) ([]model.ReleaseReviewAttempt, error) {
	if m.latestAttemptsFn != nil {
		return m.latestAttemptsFn(ctx, id)
	}
	return nil, nil
}

func TestReleaseCreateSuccess(t *testing.T) {
	var captured model.CreateRelease

	store := &mockReleaseStore{
		createFn: func(_ context.Context, p model.CreateRelease) (*model.Release, error) {
			captured = p
			return &model.Release{
				ID:        "rel12345",
				ProjectID: p.ProjectID,
				Name:      p.Name,
			}, nil
		},
	}

	svc := NewReleaseService(store)
	got, err := svc.Create(context.Background(), model.CreateRelease{
		ProjectID:   "proj-1",
		Name:        "v1.0.0",
		Description: "First release",
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if got.ID == "" {
		t.Error("expected non-empty ID in returned release")
	}
	if captured.ProjectID != "proj-1" {
		t.Errorf("store received ProjectID %q, want %q", captured.ProjectID, "proj-1")
	}
	if captured.Name != "v1.0.0" {
		t.Errorf("store received Name %q, want %q", captured.Name, "v1.0.0")
	}
	if captured.Description != "First release" {
		t.Errorf("store received Description %q, want %q", captured.Description, "First release")
	}
}

func TestReleaseCreateEmptyName(t *testing.T) {
	store := &mockReleaseStore{
		createFn: func(_ context.Context, _ model.CreateRelease) (*model.Release, error) {
			t.Fatal("store.CreateRelease should not be called with empty name")
			return nil, nil
		},
	}

	svc := NewReleaseService(store)
	_, err := svc.Create(context.Background(), model.CreateRelease{ProjectID: "proj-1", Name: ""})
	if err == nil {
		t.Fatal("expected error for empty name")
	}
	if !errors.Is(err, model.ErrInvalid) {
		t.Errorf("expected ErrInvalid, got: %v", err)
	}
}

func TestReleaseCreateEmptyProjectID(t *testing.T) {
	store := &mockReleaseStore{
		createFn: func(_ context.Context, _ model.CreateRelease) (*model.Release, error) {
			t.Fatal("store.CreateRelease should not be called with empty project_id")
			return nil, nil
		},
	}

	svc := NewReleaseService(store)
	_, err := svc.Create(context.Background(), model.CreateRelease{ProjectID: "", Name: "v1.0"})
	if err == nil {
		t.Fatal("expected error for empty project_id")
	}
	if !errors.Is(err, model.ErrInvalid) {
		t.Errorf("expected ErrInvalid, got: %v", err)
	}
}

func TestReleaseCreateInvalidStatus(t *testing.T) {
	store := &mockReleaseStore{
		createFn: func(_ context.Context, _ model.CreateRelease) (*model.Release, error) {
			t.Fatal("store.CreateRelease should not be called with invalid status")
			return nil, nil
		},
	}

	svc := NewReleaseService(store)
	_, err := svc.Create(context.Background(), model.CreateRelease{ProjectID: "proj-1", Name: "v1.0", Status: "bogus"})
	if err == nil {
		t.Fatal("expected error for invalid status")
	}
	if !errors.Is(err, model.ErrInvalid) {
		t.Errorf("expected ErrInvalid, got: %v", err)
	}
}

func TestReleaseUpdateValidStatuses(t *testing.T) {
	validStatuses := []string{"planned", "in_progress", "deployed", "cancelled", "archived"}

	for _, status := range validStatuses {
		t.Run(status, func(t *testing.T) {
			s := status // capture loop variable
			store := &mockReleaseStore{
				updateFn: func(_ context.Context, _ string, p model.UpdateRelease) (*model.Release, error) {
					return &model.Release{ID: "rel1", Status: *p.Status}, nil
				},
			}

			svc := NewReleaseService(store)
			got, err := svc.Update(context.Background(), "rel1", model.UpdateRelease{Status: &s})
			if err != nil {
				t.Fatalf("Update with %q: %v", status, err)
			}
			if got.Status != status {
				t.Errorf("returned status: got %q, want %q", got.Status, status)
			}
		})
	}
}

func TestReleaseUpdateInvalidStatus(t *testing.T) {
	bogus := "bogus"

	store := &mockReleaseStore{
		updateFn: func(_ context.Context, _ string, _ model.UpdateRelease) (*model.Release, error) {
			t.Fatal("store.UpdateRelease should not be called with invalid status")
			return nil, nil
		},
	}

	svc := NewReleaseService(store)
	_, err := svc.Update(context.Background(), "rel1", model.UpdateRelease{Status: &bogus})
	if err == nil {
		t.Fatal("expected error for invalid status")
	}
	if !errors.Is(err, model.ErrInvalid) {
		t.Errorf("expected ErrInvalid, got: %v", err)
	}
}

func TestReleaseGetDelegatesToStore(t *testing.T) {
	var capturedID string

	store := &mockReleaseStore{
		getFn: func(_ context.Context, id string) (*model.Release, error) {
			capturedID = id
			return &model.Release{ID: id, Name: "Found"}, nil
		},
	}

	svc := NewReleaseService(store)
	got, err := svc.Get(context.Background(), "rel123")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if capturedID != "rel123" {
		t.Errorf("store received ID %q, want %q", capturedID, "rel123")
	}
	if got.Name != "Found" {
		t.Errorf("Name: got %q, want %q", got.Name, "Found")
	}
}

func TestReleaseDeletePropagatesErrNotFound(t *testing.T) {
	store := &mockReleaseStore{
		deleteFn: func(_ context.Context, id string) error {
			return model.ErrNotFound
		},
	}

	svc := NewReleaseService(store)
	err := svc.Delete(context.Background(), "nonexistent")
	if err == nil {
		t.Fatal("expected error from delete")
	}
	if !errors.Is(err, model.ErrNotFound) {
		t.Errorf("expected ErrNotFound, got: %v", err)
	}
}

func TestReleaseListDelegatesToStore(t *testing.T) {
	var capturedFilter storage.ReleaseFilter

	store := &mockReleaseStore{
		listFn: func(_ context.Context, filter storage.ReleaseFilter) ([]model.Release, error) {
			capturedFilter = filter
			return []model.Release{
				{ID: "rel1", Name: "v1.0"},
				{ID: "rel2", Name: "v2.0"},
			}, nil
		},
	}

	svc := NewReleaseService(store)
	got, err := svc.List(context.Background(), storage.ReleaseFilter{ProjectID: "proj-1", Status: "planned"})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if capturedFilter.ProjectID != "proj-1" {
		t.Errorf("filter ProjectID: got %q, want %q", capturedFilter.ProjectID, "proj-1")
	}
	if capturedFilter.Status != "planned" {
		t.Errorf("filter Status: got %q, want %q", capturedFilter.Status, "planned")
	}
	if len(got) != 2 {
		t.Errorf("expected 2 releases, got %d", len(got))
	}
}

func TestReleaseArchive(t *testing.T) {
	var capturedStatus string

	store := &mockReleaseStore{
		updateFn: func(_ context.Context, _ string, p model.UpdateRelease) (*model.Release, error) {
			capturedStatus = *p.Status
			return &model.Release{ID: "rel1", Status: *p.Status}, nil
		},
	}

	svc := NewReleaseService(store)
	got, err := svc.Archive(context.Background(), "rel1")
	if err != nil {
		t.Fatalf("Archive: %v", err)
	}
	if capturedStatus != "archived" {
		t.Errorf("store received status %q, want %q", capturedStatus, "archived")
	}
	if got.Status != "archived" {
		t.Errorf("returned status: got %q, want %q", got.Status, "archived")
	}
}

func TestReleaseUnarchive(t *testing.T) {
	var capturedStatus string

	store := &mockReleaseStore{
		updateFn: func(_ context.Context, _ string, p model.UpdateRelease) (*model.Release, error) {
			capturedStatus = *p.Status
			return &model.Release{ID: "rel1", Status: *p.Status}, nil
		},
	}

	svc := NewReleaseService(store)
	got, err := svc.Unarchive(context.Background(), "rel1")
	if err != nil {
		t.Fatalf("Unarchive: %v", err)
	}
	if capturedStatus != "planned" {
		t.Errorf("store received status %q, want %q", capturedStatus, "planned")
	}
	if got.Status != "planned" {
		t.Errorf("returned status: got %q, want %q", got.Status, "planned")
	}
}

func TestReleaseArchiveUnarchiveGateRejection(t *testing.T) {
	errGate := errors.New("release transition gate rejected")

	cases := []struct {
		name       string
		fromStatus string
		toStatus   string
		action     func(context.Context, *ReleaseService, string) (*model.Release, error)
	}{
		{
			name:       "archive",
			fromStatus: string(model.ReleaseStatusPlanned),
			toStatus:   string(model.ReleaseStatusArchived),
			action: func(ctx context.Context, svc *ReleaseService, id string) (*model.Release, error) {
				return svc.Archive(ctx, id)
			},
		},
		{
			name:       "unarchive",
			fromStatus: string(model.ReleaseStatusArchived),
			toStatus:   string(model.ReleaseStatusPlanned),
			action: func(ctx context.Context, svc *ReleaseService, id string) (*model.Release, error) {
				return svc.Unarchive(ctx, id)
			},
		},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			var observedFrom, observedTo string
			var observedIntent ReleaseTransitionIntent
			id := "rel1"

			store := &mockReleaseStore{
				getFn: func(_ context.Context, gotID string) (*model.Release, error) {
					if gotID != id {
						t.Fatalf("GetRelease id = %q, want %q", gotID, id)
					}
					return &model.Release{ID: gotID, Status: tc.fromStatus}, nil
				},
				updateFn: func(_ context.Context, _ string, _ model.UpdateRelease) (*model.Release, error) {
					t.Fatal("UpdateRelease must not be called when gate rejects")
					return nil, nil
				},
			}
			gate := func(_ context.Context, gotID, fromStatus, toStatus string, intent ReleaseTransitionIntent) error {
				if gotID != id {
					t.Fatalf("gate id = %q, want %q", gotID, id)
				}
				observedFrom = fromStatus
				observedTo = toStatus
				observedIntent = intent
				return errGate
			}

			svc := NewReleaseService(store, WithReleaseTransitionGate(gate))
			got, err := tc.action(context.Background(), svc, id)
			if !errors.Is(err, errGate) {
				t.Fatalf("error = %v, want wrapping errGate", err)
			}
			if got != nil {
				t.Fatalf("release = %+v, want nil", got)
			}
			if observedFrom != tc.fromStatus {
				t.Fatalf("gate fromStatus = %q, want %q", observedFrom, tc.fromStatus)
			}
			if observedTo != tc.toStatus {
				t.Fatalf("gate toStatus = %q, want %q", observedTo, tc.toStatus)
			}
			if !observedIntent.IsZero() {
				t.Fatalf("gate intent = %+v, want zero value", observedIntent)
			}
		})
	}
}

func TestReleaseArchiveUnarchiveGateHappyPath(t *testing.T) {
	cases := []struct {
		name       string
		fromStatus string
		toStatus   string
		action     func(context.Context, *ReleaseService, string) (*model.Release, error)
	}{
		{
			name:       "archive",
			fromStatus: string(model.ReleaseStatusPlanned),
			toStatus:   string(model.ReleaseStatusArchived),
			action: func(ctx context.Context, svc *ReleaseService, id string) (*model.Release, error) {
				return svc.Archive(ctx, id)
			},
		},
		{
			name:       "unarchive",
			fromStatus: string(model.ReleaseStatusArchived),
			toStatus:   string(model.ReleaseStatusPlanned),
			action: func(ctx context.Context, svc *ReleaseService, id string) (*model.Release, error) {
				return svc.Unarchive(ctx, id)
			},
		},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			var getCalls, gateCalls, updateCalls int
			id := "rel1"

			store := &mockReleaseStore{
				getFn: func(_ context.Context, gotID string) (*model.Release, error) {
					getCalls++
					if gotID != id {
						t.Fatalf("GetRelease id = %q, want %q", gotID, id)
					}
					return &model.Release{ID: gotID, Status: tc.fromStatus}, nil
				},
				updateFn: func(_ context.Context, gotID string, p model.UpdateRelease) (*model.Release, error) {
					updateCalls++
					if gotID != id {
						t.Fatalf("UpdateRelease id = %q, want %q", gotID, id)
					}
					if p.Status == nil {
						t.Fatal("UpdateRelease status = nil, want status pointer")
					}
					if *p.Status != tc.toStatus {
						t.Fatalf("UpdateRelease status = %q, want %q", *p.Status, tc.toStatus)
					}
					return &model.Release{ID: gotID, Status: *p.Status}, nil
				},
			}
			gate := func(_ context.Context, gotID, fromStatus, toStatus string, intent ReleaseTransitionIntent) error {
				gateCalls++
				if gotID != id {
					t.Fatalf("gate id = %q, want %q", gotID, id)
				}
				if fromStatus != tc.fromStatus {
					t.Fatalf("gate fromStatus = %q, want %q", fromStatus, tc.fromStatus)
				}
				if toStatus != tc.toStatus {
					t.Fatalf("gate toStatus = %q, want %q", toStatus, tc.toStatus)
				}
				if !intent.IsZero() {
					t.Fatalf("gate intent = %+v, want zero value", intent)
				}
				return nil
			}

			svc := NewReleaseService(store, WithReleaseTransitionGate(gate))
			got, err := tc.action(context.Background(), svc, id)
			if err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
			if got == nil || got.Status != tc.toStatus {
				t.Fatalf("release = %+v, want status %q", got, tc.toStatus)
			}
			if getCalls != 1 {
				t.Fatalf("GetRelease called %d times, want 1", getCalls)
			}
			if gateCalls != 1 {
				t.Fatalf("gate called %d times, want 1", gateCalls)
			}
			if updateCalls != 1 {
				t.Fatalf("UpdateRelease called %d times, want 1", updateCalls)
			}
		})
	}
}

// TestNonDeployReleaseUpdateUnchanged pins the store-call shape of a rename,
// a description edit and a planned->in_progress transition: they take the
// unchanged version 1 path, never the atomic deploy writer, so they write no
// release review decision row.
func TestNonDeployReleaseUpdateUnchanged(t *testing.T) {
	inProgress := string(model.ReleaseStatusInProgress)
	rename := "renamed"
	description := "new description"
	cases := []struct {
		name          string
		patch         model.UpdateRelease
		currentStatus string
		wantGets      int
		wantGates     int
	}{
		{"rename", model.UpdateRelease{Name: &rename}, "planned", 0, 0},
		{"description", model.UpdateRelease{Description: &description}, "planned", 0, 0},
		{"planned to in_progress", model.UpdateRelease{Status: &inProgress}, "planned", 1, 1},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			var gets, gates, updates, atomic int
			store := &mockReleaseStore{
				getFn: func(_ context.Context, id string) (*model.Release, error) {
					gets++
					return &model.Release{ID: id, Status: tc.currentStatus}, nil
				},
				updateFn: func(_ context.Context, id string, _ model.UpdateRelease) (*model.Release, error) {
					updates++
					return &model.Release{ID: id, Status: tc.currentStatus}, nil
				},
			}
			svc := NewReleaseService(store, WithReleaseTransitionGate(func(context.Context, string, string, string, ReleaseTransitionIntent) error {
				gates++
				return nil
			}))
			svc.SetDeferralUpdate(func(context.Context, string, model.UpdateRelease, ReleaseTransitionIntent) (*model.Release, error) {
				atomic++
				return nil, errors.New("the atomic deploy writer must not run for a non-deploy update")
			})
			if _, err := svc.Update(context.Background(), "rel1", tc.patch); err != nil {
				t.Fatalf("Update: %v", err)
			}
			if gets != tc.wantGets {
				t.Fatalf("GetRelease calls = %d, want %d", gets, tc.wantGets)
			}
			if gates != tc.wantGates {
				t.Fatalf("transition gate calls = %d, want %d", gates, tc.wantGates)
			}
			if updates != 1 {
				t.Fatalf("UpdateRelease calls = %d, want 1", updates)
			}
			if atomic != 0 {
				t.Fatalf("atomic deploy writer called %d times for a non-deploy update", atomic)
			}
		})
	}
}

// TestReleaseServiceV2DeployWritesDecisionAtomically pins the service-path
// routing for a version 2 deploy: a release with at least one per-reviewer
// attempt row goes through the atomic deploy writer, never the plain store
// update, so the decision and the status change commit together. A failed
// atomic write leaves the release undeployed (UpdateRelease is never called);
// a release with no attempt rows keeps the unchanged plain path.
func TestReleaseServiceV2DeployWritesDecisionAtomically(t *testing.T) {
	deployed := string(model.ReleaseStatusDeployed)
	cases := []struct {
		name       string
		attempts   []model.ReleaseReviewAttempt
		writerErr  error
		wantAtomic int
		wantPlain  int
		wantErr    bool
	}{
		{"attempt row routes to atomic writer", []model.ReleaseReviewAttempt{{Slot: "static"}}, nil, 1, 0, false},
		{"failed decision write leaves release undeployed", []model.ReleaseReviewAttempt{{Slot: "static"}}, errors.New("decision write failed"), 1, 0, true},
		{"no attempt row keeps the plain path", nil, nil, 0, 1, false},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			var atomic, plain int
			store := &mockReleaseStore{
				getFn: func(_ context.Context, id string) (*model.Release, error) {
					return &model.Release{ID: id, Status: string(model.ReleaseStatusInProgress)}, nil
				},
				updateFn: func(_ context.Context, id string, _ model.UpdateRelease) (*model.Release, error) {
					plain++
					return &model.Release{ID: id, Status: deployed}, nil
				},
				latestAttemptsFn: func(context.Context, string) ([]model.ReleaseReviewAttempt, error) {
					return tc.attempts, nil
				},
			}
			svc := NewReleaseService(store)
			svc.SetDeferralUpdate(func(context.Context, string, model.UpdateRelease, ReleaseTransitionIntent) (*model.Release, error) {
				atomic++
				if tc.writerErr != nil {
					return nil, tc.writerErr
				}
				return &model.Release{ID: "rel1", Status: deployed}, nil
			})
			_, err := svc.Update(context.Background(), "rel1", model.UpdateRelease{Status: &deployed})
			if (err != nil) != tc.wantErr {
				t.Fatalf("Update err = %v, wantErr %v", err, tc.wantErr)
			}
			if atomic != tc.wantAtomic {
				t.Fatalf("atomic writer calls = %d, want %d", atomic, tc.wantAtomic)
			}
			if plain != tc.wantPlain {
				t.Fatalf("plain UpdateRelease calls = %d, want %d", plain, tc.wantPlain)
			}
		})
	}
}
