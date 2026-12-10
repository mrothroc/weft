// Tests for the shared releases.Create handler. Mirrors the shape
// of pkg/handlers/tasks/handler_test.go so a future contributor can read
// the two side-by-side.
//
// Covers:
//   - happy path: create with project_id, name, status, labels passes
//     through normalized envelope to the store
//   - validation: empty project_id -> ErrInvalid
//   - validation: empty name -> ErrInvalid
//   - default status -> "planned" when caller omits status
//   - labels pre-parsed by caller flow through to the store
//   - malformed label rejected with ErrInvalid (defensive re-validation)
//   - store returns nil -> ErrInvalid wrapped error
//   - store error propagates unchanged

package releases

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	weftlocalmodel "wefthq.dev/weft/plugins/weft-local/internal/model"
)

// ============================ fake store ============================

// fakeStore is an in-memory ReleaseStore for the shared handler tests.
// It records the params it was called with so assertions can verify the
// shared handler is normalizing+passing through the right shape.
type fakeStore struct {
	mu      sync.Mutex
	calls   []CreateParams
	failErr error
	returns *Release
}

func newFakeStore() *fakeStore {
	return &fakeStore{}
}

func (s *fakeStore) CreateRelease(_ context.Context, params CreateParams) (*Release, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, params)
	if s.failErr != nil {
		return nil, s.failErr
	}
	if s.returns != nil {
		clone := *s.returns
		return &clone, nil
	}
	return &Release{
		ID:          "r-1",
		ProjectID:   params.ProjectID,
		Name:        params.Name,
		Description: params.Description,
		Status:      params.Status,
		Labels:      append([]string(nil), params.Labels...),
		CreatedAt:   time.Date(2026, 5, 29, 7, 0, 0, 0, time.UTC),
		UpdatedAt:   time.Date(2026, 5, 29, 7, 0, 0, 0, time.UTC),
	}, nil
}

func (s *fakeStore) seenCalls() []CreateParams {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]CreateParams, len(s.calls))
	copy(out, s.calls)
	return out
}

// The remaining ReleaseStore methods are stubbed on fakeStore so the
// shared interface is satisfied. Create-focused tests don't exercise
// these; the ops_test.go file's dedicated fakes drive them.
func (s *fakeStore) GetRelease(_ context.Context, _ string) (*Release, error) {
	return nil, nil
}
func (s *fakeStore) UpdateRelease(_ context.Context, _ UpdateParams) (*Release, error) {
	return nil, nil
}
func (s *fakeStore) ListReleases(_ context.Context, _ ListFilter) ([]*Release, error) {
	return nil, nil
}
func (s *fakeStore) DeleteRelease(_ context.Context, _ string) error {
	return nil
}

func fixedTime(t time.Time) func() time.Time {
	return func() time.Time { return t }
}

func buildHandler(store ReleaseStore) *Handler {
	return &Handler{
		Store:         store,
		IsValidStatus: weftlocalmodel.IsReleaseStatus,
		Now:           fixedTime(time.Date(2026, 5, 29, 7, 0, 0, 0, time.UTC)),
	}
}

// ============================ happy path ============================

func TestCreate_HappyPath_PassesThroughToStore(t *testing.T) {
	store := newFakeStore()
	h := buildHandler(store)

	res, err := h.Create(context.Background(), CreateParams{
		ProjectID:   "proj-1",
		Name:        "my-release",
		Description: "a test release",
		Status:      "planned",
		Labels:      []string{"team:backend", "risk:high"},
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if res == nil || res.Release == nil {
		t.Fatal("result.Release should be populated")
	}
	if res.Release.ID != "r-1" {
		t.Errorf("ID: got %q, want r-1", res.Release.ID)
	}
	if res.Release.ProjectID != "proj-1" {
		t.Errorf("ProjectID: got %q, want proj-1", res.Release.ProjectID)
	}
	if res.Release.Name != "my-release" {
		t.Errorf("Name: got %q, want my-release", res.Release.Name)
	}
	if !reflect.DeepEqual(res.Release.Labels, []string{"team:backend", "risk:high"}) {
		t.Errorf("Labels: got %#v, want [team:backend risk:high]", res.Release.Labels)
	}

	// Store should have seen exactly one call with the normalized envelope.
	calls := store.seenCalls()
	if len(calls) != 1 {
		t.Fatalf("store calls: got %d, want 1", len(calls))
	}
	if calls[0].ProjectID != "proj-1" {
		t.Errorf("call.ProjectID: got %q, want proj-1", calls[0].ProjectID)
	}
	if calls[0].Status != "planned" {
		t.Errorf("call.Status: got %q, want planned", calls[0].Status)
	}
	if !reflect.DeepEqual(calls[0].Labels, []string{"team:backend", "risk:high"}) {
		t.Errorf("call.Labels: got %#v, want [team:backend risk:high]", calls[0].Labels)
	}
}

// ============================ validation ============================

func TestCreate_MissingProjectID_RejectsWithErrInvalid(t *testing.T) {
	// The shared handler requires project_id, so both modes refuse the create
	// when it is absent.
	h := buildHandler(newFakeStore())
	_, err := h.Create(context.Background(), CreateParams{
		ProjectID: "",
		Name:      "my-release",
	})
	if err == nil || !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid for empty project_id, got %v", err)
	}
}

func TestCreate_MissingName_RejectsWithErrInvalid(t *testing.T) {
	h := buildHandler(newFakeStore())
	_, err := h.Create(context.Background(), CreateParams{
		ProjectID: "proj-1",
		Name:      "",
	})
	if err == nil || !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid for empty name, got %v", err)
	}
}

// ============================ defaults ============================

func TestCreate_DefaultStatus_Planned(t *testing.T) {
	store := newFakeStore()
	h := buildHandler(store)
	_, err := h.Create(context.Background(), CreateParams{
		ProjectID: "proj-1",
		Name:      "my-release",
		// Status omitted -> handler defaults to "planned"
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	calls := store.seenCalls()
	if len(calls) != 1 {
		t.Fatalf("store calls: got %d, want 1", len(calls))
	}
	if calls[0].Status != "planned" {
		t.Errorf("normalized status: got %q, want planned", calls[0].Status)
	}
}

// ============================ labels ============================

func TestCreate_LabelsPassedThroughToStore(t *testing.T) {
	// The shared handler always passes Labels through to the store; the
	// cloud adapter populates storage.CreateReleaseParams.Labels (which
	// already exists on the cloud params struct).
	store := newFakeStore()
	h := buildHandler(store)
	want := []string{"team:backend", "risk:high", "owner:platform"}
	_, err := h.Create(context.Background(), CreateParams{
		ProjectID: "proj-1",
		Name:      "my-release",
		Labels:    want,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	calls := store.seenCalls()
	if !reflect.DeepEqual(calls[0].Labels, want) {
		t.Errorf("store saw Labels=%#v, want %#v", calls[0].Labels, want)
	}
}

func TestCreate_MalformedLabel_RejectedWithErrInvalid(t *testing.T) {
	// Defensive re-validation: if a caller bypasses ParseLabels and
	// passes a malformed label directly, the handler rejects rather
	// than writing a bad row.
	store := newFakeStore()
	h := buildHandler(store)
	_, err := h.Create(context.Background(), CreateParams{
		ProjectID: "proj-1",
		Name:      "my-release",
		Labels:    []string{"no-colon-here"},
	})
	if err == nil || !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid for malformed label, got %v", err)
	}
	if calls := store.seenCalls(); len(calls) != 0 {
		t.Errorf("store should not have been called; got %d calls", len(calls))
	}
}

// ============================ partial-failure paths ============================

func TestCreate_StoreReturnsNilRelease_RejectsLoudly(t *testing.T) {
	store := &fakeStore{returns: nil, failErr: nil}
	// Manually override returns with nil + nil error -- simulate a
	// misbehaving adapter so the handler surfaces a loud error rather
	// than silently returning nil.
	store.returns = nil
	// Force the fake to return (nil, nil) by emptying its defaults.
	overrideStore := &nilReleaseStore{}
	h := buildHandler(overrideStore)
	_, err := h.Create(context.Background(), CreateParams{
		ProjectID: "proj-1",
		Name:      "my-release",
	})
	if err == nil {
		t.Fatal("expected error when adapter returns nil release, got nil")
	}
}

type nilReleaseStore struct{}

func (nilReleaseStore) CreateRelease(_ context.Context, _ CreateParams) (*Release, error) {
	return nil, nil
}
func (nilReleaseStore) GetRelease(_ context.Context, _ string) (*Release, error) {
	return nil, nil
}
func (nilReleaseStore) UpdateRelease(_ context.Context, _ UpdateParams) (*Release, error) {
	return nil, nil
}
func (nilReleaseStore) ListReleases(_ context.Context, _ ListFilter) ([]*Release, error) {
	return nil, nil
}
func (nilReleaseStore) DeleteRelease(_ context.Context, _ string) error {
	return nil
}

func TestCreate_StoreError_Propagated(t *testing.T) {
	store := newFakeStore()
	store.failErr = errors.New("simulated store failure")
	h := buildHandler(store)
	_, err := h.Create(context.Background(), CreateParams{
		ProjectID: "proj-1",
		Name:      "my-release",
	})
	if err == nil || err.Error() != "simulated store failure" {
		t.Fatalf("expected store error to propagate unchanged, got %v", err)
	}
}

// ============================ fallback CreatedAt ============================

// TestCreate_FallbackCreatedAt_PopulatedOnBothWrapperAndRelease verifies that
// when the store returns a zero CreatedAt, the handler's clock-fallback is
// applied to BOTH the CreateResult.CreatedAt wrapper field AND the embedded
// Release.CreatedAt — local adapters consume the Release field directly and
// would lose the fallback if it only lived on the wrapper.
func TestCreate_FallbackCreatedAt_PopulatedOnBothWrapperAndRelease(t *testing.T) {
	store := &zeroTimeReleaseStore{}
	fixed := time.Date(2026, 5, 29, 11, 0, 0, 0, time.UTC)
	h := &Handler{Store: store, IsValidStatus: weftlocalmodel.IsReleaseStatus, Now: fixedTime(fixed)}

	res, err := h.Create(context.Background(), CreateParams{
		ProjectID: "proj-1",
		Name:      "my-release",
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if res == nil || res.Release == nil {
		t.Fatal("result.Release should be populated")
	}
	if !res.CreatedAt.Equal(fixed) {
		t.Errorf("result.CreatedAt: got %v, want %v", res.CreatedAt, fixed)
	}
	if !res.Release.CreatedAt.Equal(fixed) {
		t.Errorf("result.Release.CreatedAt: got %v, want %v (fallback should propagate to Release)",
			res.Release.CreatedAt, fixed)
	}
}

// zeroTimeReleaseStore returns a Release with a zero CreatedAt so the
// handler's fallback path executes.
type zeroTimeReleaseStore struct{}

func (zeroTimeReleaseStore) CreateRelease(_ context.Context, params CreateParams) (*Release, error) {
	return &Release{
		ID:        "r-1",
		ProjectID: params.ProjectID,
		Name:      params.Name,
		Status:    params.Status,
		// CreatedAt intentionally zero — exercises the handler fallback.
	}, nil
}
func (zeroTimeReleaseStore) GetRelease(_ context.Context, _ string) (*Release, error) {
	return nil, nil
}
func (zeroTimeReleaseStore) UpdateRelease(_ context.Context, _ UpdateParams) (*Release, error) {
	return nil, nil
}
func (zeroTimeReleaseStore) ListReleases(_ context.Context, _ ListFilter) ([]*Release, error) {
	return nil, nil
}
func (zeroTimeReleaseStore) DeleteRelease(_ context.Context, _ string) error {
	return nil
}

// ============================ label parser ============================

func TestParseLabels_HappyPath(t *testing.T) {
	got, err := ParseLabels("team:backend,risk:high")
	if err != nil {
		t.Fatalf("ParseLabels: %v", err)
	}
	want := []string{"team:backend", "risk:high"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %#v, want %#v", got, want)
	}
}

func TestParseLabels_Empty(t *testing.T) {
	got, err := ParseLabels("")
	if err != nil {
		t.Fatalf("ParseLabels: %v", err)
	}
	if got != nil {
		t.Errorf("got %#v, want nil", got)
	}
}

func TestParseLabels_Malformed_NoColon(t *testing.T) {
	_, err := ParseLabels("no-colon")
	if err == nil {
		t.Fatal("expected error for label without colon")
	}
}

func TestParseLabels_Malformed_EmptyNamespace(t *testing.T) {
	_, err := ParseLabels(":value")
	if err == nil {
		t.Fatal("expected error for label with empty namespace")
	}
}

func TestParseLabels_Malformed_UpperCaseNamespace(t *testing.T) {
	_, err := ParseLabels("Team:backend")
	if err == nil {
		t.Fatal("expected error for label with uppercase namespace")
	}
}

// TestDefaultLabelParser_DelegatesToPackageParseLabels was removed when
// the unused LabelParser interface + DefaultLabelParser type were deleted.
// ParseLabels is still covered by TestParseLabels_* above.
