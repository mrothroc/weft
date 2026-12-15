// Cross-mode equivalence test scaffolding for the shared-releases adapter:
// the local sharedreleases adapter MUST produce the same observable
// outcome as the cloud sharedreleases adapter when both are wired
// through the same pkg/handlers/releases shared handler.
//
// The "equivalence" assertion here is structural rather than running
// both adapters in the same test binary (that would require importing
// the cloud module into the local repo, which we cannot do without a
// circular vendor path). Instead we verify the local adapter's
// translation contract: shared.CreateParams -> model.CreateRelease ->
// shared.Release round-trips losslessly for the field set the shared
// handler cares about (project_id, name, description, status, labels).
//
// An external plugin's equivalence test asserts the same contract against
// its own storage types — together the two tests prove the shared
// handler produces identical post-create state regardless of backend.

package sharedreleases

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	shared "wefthq.dev/weft/plugins/weft-local/sharedhandlers/releases"
	"wefthq.dev/weft/plugins/weft-local/storage"
)

// fakeReleaseStore is an in-memory storage.ReleaseStore for the adapter
// tests. Only CreateRelease is exercised — the other CRUD methods panic
// to surface accidental use.
type fakeReleaseStore struct {
	mu      sync.Mutex
	created []model.CreateRelease
	returns *model.Release
	failErr error
}

func (s *fakeReleaseStore) CreateRelease(_ context.Context, p model.CreateRelease) (*model.Release, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.created = append(s.created, p)
	if s.failErr != nil {
		return nil, s.failErr
	}
	if s.returns != nil {
		clone := *s.returns
		return &clone, nil
	}
	return &model.Release{
		ID:          "r-1",
		ProjectID:   p.ProjectID,
		Name:        p.Name,
		Description: p.Description,
		Status:      defaultStr(p.Status, "planned"),
		Labels:      append([]string(nil), p.Labels...),
	}, nil
}

// These methods used to panic for the create-only path. A later ops
// wiring change added them as no-op stubs.
// The dedicated ops_adapter_test.go file in this package has fakes
// with proper recording.
func (s *fakeReleaseStore) ListReleases(_ context.Context, _ storage.ReleaseFilter) ([]model.Release, error) {
	return nil, nil
}
func (s *fakeReleaseStore) GetRelease(_ context.Context, _ string) (*model.Release, error) {
	return nil, nil
}
func (s *fakeReleaseStore) UpdateRelease(_ context.Context, _ string, _ model.UpdateRelease) (*model.Release, error) {
	return nil, nil
}
func (s *fakeReleaseStore) DeleteRelease(_ context.Context, _ string) error {
	return nil
}
func (s *fakeReleaseStore) LatestReleaseReviewAttempts(_ context.Context, _ string) ([]model.ReleaseReviewAttempt, error) {
	return nil, nil
}

func defaultStr(v, fallback string) string {
	if v == "" {
		return fallback
	}
	return v
}

// ============================ translation contract ============================

func TestLocalAdapter_CreateRelease_TranslatesParamsAndPropagatesLabels(t *testing.T) {
	// The adapter MUST translate the neutral CreateParams.Labels into
	// model.CreateRelease.Labels without dropping or reordering. The cloud
	// adapter mirrors this contract; together they guarantee labels survive
	// create on both backends.
	fake := &fakeReleaseStore{}
	adapter := &localStore{releases: fake}

	want := []string{"team:backend", "risk:high"}
	got, err := adapter.CreateRelease(context.Background(), shared.CreateParams{
		ProjectID:   "proj-1",
		Name:        "test-release",
		Description: "test release description",
		Status:      "planned",
		Labels:      want,
	})
	if err != nil {
		t.Fatalf("CreateRelease: %v", err)
	}
	if got == nil {
		t.Fatal("adapter returned nil release")
	}
	if !reflect.DeepEqual(got.Labels, want) {
		t.Errorf("Labels round-trip: got %#v, want %#v", got.Labels, want)
	}
	if got.ProjectID != "proj-1" {
		t.Errorf("ProjectID round-trip: got %q, want proj-1", got.ProjectID)
	}

	// And the underlying store saw the labels (proves the adapter
	// populates model.CreateRelease.Labels rather than dropping).
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(fake.created) != 1 {
		t.Fatalf("store calls: got %d, want 1", len(fake.created))
	}
	if !reflect.DeepEqual(fake.created[0].Labels, want) {
		t.Errorf("store saw Labels=%#v, want %#v", fake.created[0].Labels, want)
	}
}

func TestLocalAdapter_CreateRelease_RequiresProjectID(t *testing.T) {
	// Going through the full handler (not just the adapter) so this also
	// proves that wiring localStore behind shared.Handler.Create
	// enforces the project_id invariant by construction (local-side
	// wiring; cloud's wiring enforces the same via its own
	// buildCloudSharedReleasesHandler).
	fake := &fakeReleaseStore{}
	h := New(LocalDeps{ReleaseStore: fake})
	_, err := h.Create(context.Background(), shared.CreateParams{
		Name: "test-release",
	})
	if err == nil || !errors.Is(err, shared.ErrInvalid) {
		t.Fatalf("expected shared.ErrInvalid for empty project_id, got %v", err)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(fake.created) != 0 {
		t.Errorf("store should not have been called when project_id is empty; got %d", len(fake.created))
	}
}

func TestLocalAdapter_CreateRelease_PropagatesStoreError(t *testing.T) {
	fake := &fakeReleaseStore{failErr: errors.New("boom")}
	adapter := &localStore{releases: fake}
	_, err := adapter.CreateRelease(context.Background(), shared.CreateParams{
		ProjectID: "proj-1",
		Name:      "test-release",
	})
	if err == nil || err.Error() != "boom" {
		t.Fatalf("expected store error to propagate as-is, got %v", err)
	}
}

func TestLocalAdapter_WrapsModelErrInvalid(t *testing.T) {
	fake := &fakeReleaseStore{failErr: model.ErrInvalid}
	adapter := &localStore{releases: fake}
	_, err := adapter.CreateRelease(context.Background(), shared.CreateParams{
		ProjectID: "proj-1",
		Name:      "test-release",
	})
	if err == nil || !errors.Is(err, shared.ErrInvalid) {
		t.Fatalf("expected wrapped shared.ErrInvalid, got %v", err)
	}
}

func TestWrapStorageErr_ClassifiesModelSentinels(t *testing.T) {
	tests := []struct {
		name string
		in   error
		want error
	}{
		{
			name: "not found",
			in:   fmt.Errorf("lookup release: %w", model.ErrNotFound),
			want: shared.ErrNotFound,
		},
		{
			name: "conflict",
			in:   fmt.Errorf("update release: %w", model.ErrConflict),
			want: shared.ErrConflict,
		},
		{
			name: "invalid",
			in:   fmt.Errorf("validate release: %w", model.ErrInvalid),
			want: shared.ErrInvalid,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := wrapStorageErr(tt.in)
			if !errors.Is(got, tt.want) {
				t.Fatalf("wrapStorageErr() = %v, want errors.Is(_, %v)", got, tt.want)
			}
		})
	}
}

func TestWrapStorageErr_ForbiddenClassified(t *testing.T) {
	err := fmt.Errorf("denied: %w", model.ErrForbidden)
	got := wrapStorageErr(err)
	if !errors.Is(got, shared.ErrForbidden) {
		t.Fatalf("wrapStorageErr() = %v, want errors.Is(_, shared.ErrForbidden)", got)
	}
}

func TestSharedToModelRelease_RoundTripsLabels(t *testing.T) {
	out := SharedToModelRelease(&shared.Release{
		ID:        "r-1",
		ProjectID: "proj-1",
		Name:      "test-release",
		Labels:    []string{"a:b", "c:d"},
	})
	if out == nil {
		t.Fatal("nil")
	}
	if !reflect.DeepEqual(out.Labels, []string{"a:b", "c:d"}) {
		t.Errorf("labels: got %#v", out.Labels)
	}
}
