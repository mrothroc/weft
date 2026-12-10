// Tests for the shared releases ops (Get, Update, List, Delete,
// Archive, Unarchive, AddDep, RemoveDep, ListDeps). Mirrors the shape
// of handler_test.go (Create) so a future contributor can read all
// op tests in the same idiom.
//
// Covers per-op:
//   - happy path: store sees normalized envelope, result populated
//   - validation: empty id / required field / invalid value -> ErrInvalid
//   - error propagation: store errors flow through unwrapped

package releases

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"

	weftlocalmodel "wefthq.dev/weft/plugins/weft-local/internal/model"
)

// ============================ fakeOpsStore ============================

// fakeOpsStore implements ReleaseStore with per-op record/return slots
// so each test can configure its own success/failure path and inspect
// the params the handler sent. Distinct from fakeStore (which tracks
// CreateParams only) so the Create tests stay independent of op
// behavior changes.
type fakeOpsStore struct {
	mu sync.Mutex

	// recorded params per op
	getIDs       []string
	updateParams []UpdateParams
	listFilters  []ListFilter
	deleteIDs    []string

	// configured returns
	getReturn    *Release
	updateReturn *Release
	listReturn   []*Release
	failGet      error
	failUpdate   error
	failList     error
	failDelete   error
}

func newTestHandler(store ReleaseStore) *Handler {
	return &Handler{Store: store, IsValidStatus: weftlocalmodel.IsReleaseStatus}
}

func (s *fakeOpsStore) CreateRelease(_ context.Context, _ CreateParams) (*Release, error) {
	return nil, errors.New("unused")
}

func (s *fakeOpsStore) GetRelease(_ context.Context, id string) (*Release, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.getIDs = append(s.getIDs, id)
	if s.failGet != nil {
		return nil, s.failGet
	}
	if s.getReturn != nil {
		clone := *s.getReturn
		return &clone, nil
	}
	return &Release{ID: id, Name: "release-" + id, Status: "planned"}, nil
}

func (s *fakeOpsStore) UpdateRelease(_ context.Context, p UpdateParams) (*Release, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.updateParams = append(s.updateParams, p)
	if s.failUpdate != nil {
		return nil, s.failUpdate
	}
	r := &Release{ID: p.ID, Name: "updated-" + p.ID, Status: "planned"}
	if s.updateReturn != nil {
		clone := *s.updateReturn
		r = &clone
	}
	if p.Status != nil {
		r.Status = *p.Status
	}
	return r, nil
}

func (s *fakeOpsStore) ListReleases(_ context.Context, f ListFilter) ([]*Release, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.listFilters = append(s.listFilters, f)
	if s.failList != nil {
		return nil, s.failList
	}
	if s.listReturn != nil {
		out := make([]*Release, len(s.listReturn))
		for i, r := range s.listReturn {
			clone := *r
			out[i] = &clone
		}
		return out, nil
	}
	return nil, nil
}

func (s *fakeOpsStore) DeleteRelease(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.deleteIDs = append(s.deleteIDs, id)
	return s.failDelete
}

func (s *fakeOpsStore) seenGetIDs() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, len(s.getIDs))
	copy(out, s.getIDs)
	return out
}

func (s *fakeOpsStore) seenUpdateParams() []UpdateParams {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]UpdateParams, len(s.updateParams))
	copy(out, s.updateParams)
	return out
}

func (s *fakeOpsStore) seenListFilters() []ListFilter {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]ListFilter, len(s.listFilters))
	copy(out, s.listFilters)
	return out
}

func (s *fakeOpsStore) seenDeleteIDs() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, len(s.deleteIDs))
	copy(out, s.deleteIDs)
	return out
}

// fakeDepStore implements ReleaseDependencyStore.
//
// createReturnCreated controls the bool returned from CreateReleaseDependency.
// It is initialised to its zero-value (false) but the constructor helper
// newFakeDepStore (used by all tests below) sets it to true so existing
// HappyPath tests continue to assert the canonical create case without
// modification. Tests that want to simulate the already-existed branch
// either use a zero-value struct literal directly or call
// `f.createReturnCreated = false` after construction.
type fakeDepStore struct {
	mu sync.Mutex

	createCalls []CreateDependencyParams
	listCalls   []ListDependenciesParams
	deleteCalls []DeleteDependencyParams

	createReturn        *ReleaseDependency
	createReturnCreated bool // see field doc above
	listReturn          []*ReleaseDependency
	failCreate          error
	failList            error
	failDelete          error
}

// newFakeDepStore returns a fakeDepStore configured to mimic the
// fresh-insert path (Created=true). Tests covering the
// already-existed branch construct &fakeDepStore{} directly so the
// `Created=false` default is explicit at the call site.
func newFakeDepStore() *fakeDepStore {
	return &fakeDepStore{createReturnCreated: true}
}

func (s *fakeDepStore) CreateReleaseDependency(_ context.Context, p CreateDependencyParams) (*ReleaseDependency, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.createCalls = append(s.createCalls, p)
	if s.failCreate != nil {
		return nil, false, s.failCreate
	}
	if s.createReturn != nil {
		clone := *s.createReturn
		return &clone, s.createReturnCreated, nil
	}
	return &ReleaseDependency{
		ID:                 "dep-1",
		ReleaseID:          p.ReleaseID,
		DependsOnReleaseID: p.DependsOnReleaseID,
		DependencyType:     p.DependencyType,
		Description:        p.Description,
	}, s.createReturnCreated, nil
}

func (s *fakeDepStore) ListReleaseDependencies(_ context.Context, p ListDependenciesParams) ([]*ReleaseDependency, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.listCalls = append(s.listCalls, p)
	if s.failList != nil {
		return nil, s.failList
	}
	out := make([]*ReleaseDependency, len(s.listReturn))
	for i, d := range s.listReturn {
		clone := *d
		out[i] = &clone
	}
	return out, nil
}

func (s *fakeDepStore) DeleteReleaseDependency(_ context.Context, p DeleteDependencyParams) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.deleteCalls = append(s.deleteCalls, p)
	return s.failDelete
}

// ============================ Get ============================

func TestGet_HappyPath_ReturnsRelease(t *testing.T) {
	store := &fakeOpsStore{}
	h := &Handler{Store: store}

	rel, err := h.Get(context.Background(), "r-1")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if rel == nil || rel.ID != "r-1" {
		t.Fatalf("expected release with ID r-1, got %+v", rel)
	}
	if got := store.seenGetIDs(); !reflect.DeepEqual(got, []string{"r-1"}) {
		t.Errorf("store.GetRelease called with %v, want [r-1]", got)
	}
}

func TestGet_EmptyID_RejectsWithErrInvalid(t *testing.T) {
	h := &Handler{Store: &fakeOpsStore{}}
	_, err := h.Get(context.Background(), "")
	if err == nil || !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid, got %v", err)
	}
}

func TestGet_StoreError_Propagated(t *testing.T) {
	want := errors.New("simulated get failure")
	store := &fakeOpsStore{failGet: want}
	h := &Handler{Store: store}
	_, err := h.Get(context.Background(), "r-1")
	if err == nil || err.Error() != want.Error() {
		t.Fatalf("expected %v, got %v", want, err)
	}
}

// ============================ Update ============================

func TestUpdate_HappyPath_PassesThroughToStore(t *testing.T) {
	store := &fakeOpsStore{}
	h := newTestHandler(store)

	name := "new-name"
	desc := "new-desc"
	status := "in_progress"
	res, err := h.Update(context.Background(), UpdateParams{
		ID:          "r-1",
		Name:        &name,
		Description: &desc,
		Status:      &status,
	})
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	if res == nil || res.Release == nil {
		t.Fatal("result.Release should be populated")
	}
	if res.Release.Status != "in_progress" {
		t.Errorf("status: got %q, want in_progress", res.Release.Status)
	}
	calls := store.seenUpdateParams()
	if len(calls) != 1 {
		t.Fatalf("store calls: got %d, want 1", len(calls))
	}
	if calls[0].ID != "r-1" {
		t.Errorf("ID: got %q, want r-1", calls[0].ID)
	}
	if calls[0].Name == nil || *calls[0].Name != "new-name" {
		t.Errorf("Name: got %v, want new-name", calls[0].Name)
	}
}

func TestUpdate_EmptyID_RejectsWithErrInvalid(t *testing.T) {
	// Handler refuses empty id regardless of caller-side parameter naming
	// (`id` vs `release_id`).
	h := &Handler{Store: &fakeOpsStore{}}
	name := "x"
	_, err := h.Update(context.Background(), UpdateParams{Name: &name})
	if err == nil || !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid, got %v", err)
	}
}

func TestUpdate_NoFieldsSet_RejectsWithErrInvalid(t *testing.T) {
	h := &Handler{Store: &fakeOpsStore{}}
	_, err := h.Update(context.Background(), UpdateParams{ID: "r-1"})
	if err == nil || !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid, got %v", err)
	}
}

func TestUpdate_EmptyStringClearing_PreservedNotDropped(t *testing.T) {
	// A non-nil empty-string pointer means "clear this column" and MUST
	// be passed through to the store, not dropped.
	store := &fakeOpsStore{}
	h := &Handler{Store: store}
	clear := ""
	_, err := h.Update(context.Background(), UpdateParams{
		ID:          "r-1",
		Description: &clear,
	})
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	calls := store.seenUpdateParams()
	if len(calls) != 1 {
		t.Fatalf("store calls: got %d, want 1", len(calls))
	}
	if calls[0].Description == nil {
		t.Fatal("Description should be non-nil (empty-string clear intent)")
	}
	if *calls[0].Description != "" {
		t.Errorf("Description: got %q, want empty string", *calls[0].Description)
	}
}

func TestUpdate_AcceptanceCriteria_RejectedWithErrInvalid(t *testing.T) {
	// There is no release-level acceptance column on any backend, so a
	// non-nil AcceptanceCriteria must be rejected with ErrInvalid at the
	// handler boundary (not silently dropped at the store). Acceptance
	// criteria are modeled on tasks/epics only. User decision 2026-06-16.
	store := &fakeOpsStore{}
	h := &Handler{Store: store}
	ac := "## Acceptance\n- gate passes"
	_, err := h.Update(context.Background(), UpdateParams{
		ID:                 "r-1",
		AcceptanceCriteria: &ac,
	})
	if err == nil || !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid for release-level acceptance_criteria, got %v", err)
	}
	if calls := store.seenUpdateParams(); len(calls) != 0 {
		t.Fatalf("store.UpdateRelease must not be called when acceptance_criteria is rejected; got %d call(s)", len(calls))
	}
}

func TestUpdate_InvalidStatus_RejectsWithErrInvalid(t *testing.T) {
	h := newTestHandler(&fakeOpsStore{})
	bogus := "definitely-not-a-status"
	_, err := h.Update(context.Background(), UpdateParams{
		ID:     "r-1",
		Status: &bogus,
	})
	if err == nil || !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid, got %v", err)
	}
}

func TestStatusValidation_NilPredicateFailsClosed(t *testing.T) {
	assertNotConfigured := func(t *testing.T, err error) {
		t.Helper()
		if err == nil {
			t.Fatal("expected error, got nil")
		}
		if !strings.Contains(err.Error(), "release status validation not configured") {
			t.Fatalf("error = %v, want release status validation not configured", err)
		}
		if !errors.Is(err, ErrInvalid) {
			t.Fatalf("expected ErrInvalid, got %v", err)
		}
	}

	t.Run("Update with status", func(t *testing.T) {
		h := &Handler{Store: &fakeOpsStore{}}
		status := "planned"
		_, err := h.Update(context.Background(), UpdateParams{ID: "r-1", Status: &status})
		assertNotConfigured(t, err)
	})

	t.Run("List with status filter", func(t *testing.T) {
		h := &Handler{Store: &fakeOpsStore{}}
		_, err := h.List(context.Background(), ListFilter{StatusFilter: "planned"})
		assertNotConfigured(t, err)
	})

	t.Run("Archive", func(t *testing.T) {
		h := &Handler{Store: &fakeOpsStore{}}
		_, err := h.Archive(context.Background(), "r-1")
		assertNotConfigured(t, err)
	})

	t.Run("Unarchive", func(t *testing.T) {
		h := &Handler{Store: &fakeOpsStore{}}
		_, err := h.Unarchive(context.Background(), "r-1")
		assertNotConfigured(t, err)
	})
}

func TestUpdate_NilPredicateAllowedWhenStatusNotTouched(t *testing.T) {
	store := &fakeOpsStore{}
	h := &Handler{Store: store}
	name := "new-name"
	res, err := h.Update(context.Background(), UpdateParams{ID: "r-1", Name: &name})
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	if res == nil || res.Release == nil {
		t.Fatal("result.Release should be populated")
	}
	if len(store.seenUpdateParams()) != 1 {
		t.Fatalf("store update calls: got %d, want 1", len(store.seenUpdateParams()))
	}
}

func TestUpdate_InjectedPredicateIsAuthoritative(t *testing.T) {
	store := &fakeOpsStore{}
	h := &Handler{
		Store: store,
		IsValidStatus: func(s string) bool {
			return s == "weird_status"
		},
	}

	weird := "weird_status"
	res, err := h.Update(context.Background(), UpdateParams{ID: "r-1", Status: &weird})
	if err != nil {
		t.Fatalf("Update weird_status: %v", err)
	}
	if res.Release.Status != "weird_status" {
		t.Fatalf("status: got %q, want weird_status", res.Release.Status)
	}

	planned := "planned"
	_, err = h.Update(context.Background(), UpdateParams{ID: "r-2", Status: &planned})
	if err == nil || !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid for planned under custom predicate, got %v", err)
	}
	if want := `invalid status "planned"`; !strings.Contains(err.Error(), want) {
		t.Fatalf("error = %v, want %s", err, want)
	}
}

func TestUpdate_InvalidLabel_RejectsWithErrInvalid(t *testing.T) {
	h := &Handler{Store: &fakeOpsStore{}}
	bad := []string{"no-colon"}
	_, err := h.Update(context.Background(), UpdateParams{
		ID:     "r-1",
		Labels: &bad,
	})
	if err == nil || !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid, got %v", err)
	}
}

// ============================ List ============================

func TestList_HappyPath_RoundTripsFilter(t *testing.T) {
	store := &fakeOpsStore{
		listReturn: []*Release{
			{ID: "r-1", Status: "planned"},
			{ID: "r-2", Status: "planned"},
		},
	}
	h := newTestHandler(store)

	res, err := h.List(context.Background(), ListFilter{
		ProjectID:    "proj-1",
		StatusFilter: "planned,in_progress",
		Limit:        50,
	})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if res == nil || len(res.Releases) != 2 {
		t.Fatalf("expected 2 releases, got %+v", res)
	}
	calls := store.seenListFilters()
	if len(calls) != 1 {
		t.Fatalf("store calls: got %d, want 1", len(calls))
	}
	if calls[0].ProjectID != "proj-1" {
		t.Errorf("ProjectID: got %q, want proj-1", calls[0].ProjectID)
	}
	if calls[0].StatusFilter != "planned,in_progress" {
		t.Errorf("StatusFilter: got %q, want planned,in_progress", calls[0].StatusFilter)
	}
	if calls[0].Limit != 51 {
		// handler fetches limit+1 to compute has_more accurately
		t.Errorf("Limit: got %d, want 51 (limit+1 probe)", calls[0].Limit)
	}
}

func TestList_DefaultLimitApplied(t *testing.T) {
	store := &fakeOpsStore{}
	h := &Handler{Store: store}
	res, err := h.List(context.Background(), ListFilter{})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if res.Limit != defaultListLimit {
		t.Errorf("Limit: got %d, want %d", res.Limit, defaultListLimit)
	}
}

func TestList_InvalidStatusInFilter_RejectsWithErrInvalid(t *testing.T) {
	h := newTestHandler(&fakeOpsStore{})
	_, err := h.List(context.Background(), ListFilter{
		StatusFilter: "planned,bogus-status",
	})
	if err == nil || !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid, got %v", err)
	}
}

func TestList_HasMore_TrimsToLimit(t *testing.T) {
	// Store returns limit+1 rows; handler reports has_more=true and
	// trims back to limit.
	store := &fakeOpsStore{
		listReturn: []*Release{
			{ID: "1"}, {ID: "2"}, {ID: "3"}, {ID: "4"},
		},
	}
	h := &Handler{Store: store}
	res, err := h.List(context.Background(), ListFilter{Limit: 3})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(res.Releases) != 3 {
		t.Errorf("trimmed releases: got %d, want 3", len(res.Releases))
	}
	if !res.HasMore {
		t.Error("HasMore: got false, want true")
	}
}

// ============================ Delete ============================

func TestDelete_HappyPath_CallsStore(t *testing.T) {
	store := &fakeOpsStore{}
	h := &Handler{Store: store}
	if err := h.Delete(context.Background(), "r-1"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if got := store.seenDeleteIDs(); !reflect.DeepEqual(got, []string{"r-1"}) {
		t.Errorf("store.DeleteRelease called with %v, want [r-1]", got)
	}
}

func TestDelete_EmptyID_RejectsWithErrInvalid(t *testing.T) {
	h := &Handler{Store: &fakeOpsStore{}}
	if err := h.Delete(context.Background(), ""); err == nil || !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid, got %v", err)
	}
}

// ============================ Archive / Unarchive ============================

func TestArchive_SetsStatusArchivedViaUpdate(t *testing.T) {
	store := &fakeOpsStore{}
	h := newTestHandler(store)
	res, err := h.Archive(context.Background(), "r-1")
	if err != nil {
		t.Fatalf("Archive: %v", err)
	}
	if res == nil || res.Release == nil {
		t.Fatal("result.Release should be populated")
	}
	if res.Release.Status != statusArchived {
		t.Errorf("status: got %q, want %q", res.Release.Status, statusArchived)
	}
	calls := store.seenUpdateParams()
	if len(calls) != 1 || calls[0].Status == nil || *calls[0].Status != statusArchived {
		t.Errorf("UpdateRelease called with %+v, want Status=archived", calls)
	}
}

func TestUnarchive_SetsStatusPlannedViaUpdate(t *testing.T) {
	store := &fakeOpsStore{}
	h := newTestHandler(store)
	res, err := h.Unarchive(context.Background(), "r-1")
	if err != nil {
		t.Fatalf("Unarchive: %v", err)
	}
	if res.Release.Status != statusPlanned {
		t.Errorf("status: got %q, want %q", res.Release.Status, statusPlanned)
	}
}

func TestArchive_EmptyID_RejectsWithErrInvalid(t *testing.T) {
	h := &Handler{Store: &fakeOpsStore{}}
	_, err := h.Archive(context.Background(), "")
	if err == nil || !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid, got %v", err)
	}
}

// ============================ AddDep ============================

func TestAddDep_HappyPath_CreatesDependency(t *testing.T) {
	store := &fakeOpsStore{}
	depStore := newFakeDepStore()
	h := &Handler{Store: store, DepStore: depStore}

	res, err := h.AddDep(context.Background(), CreateDependencyParams{
		ReleaseID:          "r-1",
		DependsOnReleaseID: "r-2",
	})
	if err != nil {
		t.Fatalf("AddDep: %v", err)
	}
	if res == nil || res.Dependency == nil {
		t.Fatal("result.Dependency should be populated")
	}
	if !res.Created {
		t.Error("Created: got false, want true")
	}
}

// TestAddDep_ExistingEdge_CreatedFalse exercises the idempotency contract:
// when the adapter reports `created=false` (an idempotent return of an
// already-existing edge), the handler MUST surface that as
// AddDepResult.Created=false rather than the prior hardcoded true.
func TestAddDep_ExistingEdge_CreatedFalse(t *testing.T) {
	depStore := &fakeDepStore{
		createReturn: &ReleaseDependency{
			ID:                 "dep-existing",
			ReleaseID:          "r-1",
			DependsOnReleaseID: "r-2",
		},
		createReturnCreated: false,
	}
	h := &Handler{Store: &fakeOpsStore{}, DepStore: depStore}

	res, err := h.AddDep(context.Background(), CreateDependencyParams{
		ReleaseID:          "r-1",
		DependsOnReleaseID: "r-2",
	})
	if err != nil {
		t.Fatalf("AddDep: %v", err)
	}
	if res == nil || res.Dependency == nil {
		t.Fatal("result.Dependency should be populated even when not freshly created")
	}
	if res.Created {
		t.Error("Created: got true, want false (adapter signalled existing-edge)")
	}
	if res.Dependency.ID != "dep-existing" {
		t.Errorf("Dependency.ID: got %q, want dep-existing (handler must return the existing row from the adapter)", res.Dependency.ID)
	}
}

// TestAddDep_AdapterError_PropagatesError ensures a non-conflict adapter
// error is surfaced unmodified rather than being swallowed into a
// synthesized success result. Closes a regression class where a
// hardcoded Created=true could mask error reporting.
func TestAddDep_AdapterError_PropagatesError(t *testing.T) {
	boom := errors.New("boom")
	depStore := &fakeDepStore{failCreate: boom}
	h := &Handler{Store: &fakeOpsStore{}, DepStore: depStore}

	res, err := h.AddDep(context.Background(), CreateDependencyParams{
		ReleaseID:          "r-1",
		DependsOnReleaseID: "r-2",
	})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if !errors.Is(err, boom) {
		t.Errorf("error: got %v, want wrap of %v", err, boom)
	}
	if res != nil {
		t.Errorf("result: got %+v, want nil", res)
	}
}

func TestAddDep_NoDepStore_RejectsWithErrInvalid(t *testing.T) {
	h := &Handler{Store: &fakeOpsStore{}}
	_, err := h.AddDep(context.Background(), CreateDependencyParams{
		ReleaseID:          "r-1",
		DependsOnReleaseID: "r-2",
	})
	if err == nil || !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid, got %v", err)
	}
}

func TestAddDep_SelfDependency_RejectsWithErrInvalid(t *testing.T) {
	h := &Handler{Store: &fakeOpsStore{}, DepStore: newFakeDepStore()}
	_, err := h.AddDep(context.Background(), CreateDependencyParams{
		ReleaseID:          "r-1",
		DependsOnReleaseID: "r-1",
	})
	if err == nil || !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid, got %v", err)
	}
}

// ============================ RemoveDep ============================

func TestRemoveDep_ByDependencyID_HappyPath(t *testing.T) {
	depStore := &fakeDepStore{}
	h := &Handler{Store: &fakeOpsStore{}, DepStore: depStore}

	if err := h.RemoveDep(context.Background(), DeleteDependencyParams{DependencyID: "dep-1"}); err != nil {
		t.Fatalf("RemoveDep: %v", err)
	}
}

func TestRemoveDep_ByEdge_HappyPath(t *testing.T) {
	depStore := &fakeDepStore{}
	h := &Handler{Store: &fakeOpsStore{}, DepStore: depStore}

	if err := h.RemoveDep(context.Background(), DeleteDependencyParams{
		ReleaseID:          "r-1",
		DependsOnReleaseID: "r-2",
	}); err != nil {
		t.Fatalf("RemoveDep: %v", err)
	}
}

func TestRemoveDep_NoIdentifiers_RejectsWithErrInvalid(t *testing.T) {
	h := &Handler{Store: &fakeOpsStore{}, DepStore: &fakeDepStore{}}
	if err := h.RemoveDep(context.Background(), DeleteDependencyParams{}); err == nil || !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid, got %v", err)
	}
}

// ============================ ListDeps ============================

func TestListDeps_HappyPath_DefaultDirectionAll(t *testing.T) {
	depStore := &fakeDepStore{
		listReturn: []*ReleaseDependency{{ID: "dep-1"}, {ID: "dep-2"}},
	}
	h := &Handler{Store: &fakeOpsStore{}, DepStore: depStore}

	res, err := h.ListDeps(context.Background(), ListDependenciesParams{ReleaseID: "r-1"})
	if err != nil {
		t.Fatalf("ListDeps: %v", err)
	}
	if res.Direction != "all" {
		t.Errorf("Direction: got %q, want all", res.Direction)
	}
	if len(res.Dependencies) != 2 {
		t.Errorf("Dependencies: got %d, want 2", len(res.Dependencies))
	}
}

func TestListDeps_InvalidDirection_RejectsWithErrInvalid(t *testing.T) {
	h := &Handler{Store: &fakeOpsStore{}, DepStore: &fakeDepStore{}}
	_, err := h.ListDeps(context.Background(), ListDependenciesParams{
		ReleaseID: "r-1",
		Direction: "sideways",
	})
	if err == nil || !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid, got %v", err)
	}
}

func TestListDeps_EmptyReleaseID_RejectsWithErrInvalid(t *testing.T) {
	h := &Handler{Store: &fakeOpsStore{}, DepStore: &fakeDepStore{}}
	_, err := h.ListDeps(context.Background(), ListDependenciesParams{})
	if err == nil || !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid, got %v", err)
	}
}
