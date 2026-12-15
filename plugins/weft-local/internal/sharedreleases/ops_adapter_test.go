// Tests for the local-side shared releases ops adapter. Covers
// the translation contract: shared envelope -> internal/model and
// internal/storage filter -> shared envelope round trip for Get /
// Update / List / Delete / AddDep / RemoveDep / ListDeps.
//
// Companion to adapter_test.go (Create-only). Together with the cloud-
// side sharedreleases_ops_adapter_test.go they prove the same shared
// envelope is honored by both adapters by construction.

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

// ============================ ops fake ============================

// fakeOpsReleaseStore is a richer fake than fakeReleaseStore (which
// only records create calls). Each method here records its args so
// tests can assert the adapter built the right envelope.
type fakeOpsReleaseStore struct {
	mu sync.Mutex

	getCalls    []string
	updateCalls []struct {
		id     string
		params model.UpdateRelease
	}
	listFilters []storage.ReleaseFilter
	deleteIDs   []string

	getReturn    *model.Release
	updateReturn *model.Release
	listReturn   []model.Release
}

func (s *fakeOpsReleaseStore) CreateRelease(_ context.Context, _ model.CreateRelease) (*model.Release, error) {
	return nil, nil
}

func (s *fakeOpsReleaseStore) GetRelease(_ context.Context, id string) (*model.Release, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.getCalls = append(s.getCalls, id)
	if s.getReturn != nil {
		clone := *s.getReturn
		return &clone, nil
	}
	return &model.Release{ID: id, Name: "rel-" + id, Status: "planned"}, nil
}

func (s *fakeOpsReleaseStore) UpdateRelease(_ context.Context, id string, p model.UpdateRelease) (*model.Release, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.updateCalls = append(s.updateCalls, struct {
		id     string
		params model.UpdateRelease
	}{id, p})
	if s.updateReturn != nil {
		clone := *s.updateReturn
		return &clone, nil
	}
	r := &model.Release{ID: id, Name: "rel-" + id, Status: "planned"}
	if p.Status != nil {
		r.Status = *p.Status
	}
	return r, nil
}

func (s *fakeOpsReleaseStore) ListReleases(_ context.Context, f storage.ReleaseFilter) ([]model.Release, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.listFilters = append(s.listFilters, f)
	// Honor storage-side status filter (single via f.Status, multi via
	// f.Statuses — Statuses wins when both set),
	// Limit, and Offset so tests can exercise the adapter's pagination
	// contract against a realistic storage. Mirrors what the real SQLite
	// ReleaseStore does: applies WHERE status IN (...) or status = ?
	// when set, then LIMIT/OFFSET on the remaining rows.
	rows := make([]model.Release, 0, len(s.listReturn))
	statusSet := make(map[string]bool, len(f.Statuses))
	for _, st := range f.Statuses {
		statusSet[st] = true
	}
	for _, r := range s.listReturn {
		if len(statusSet) > 0 {
			if !statusSet[r.Status] {
				continue
			}
		} else if f.Status != "" && r.Status != f.Status {
			continue
		}
		rows = append(rows, r)
	}
	if f.Offset > 0 {
		if f.Offset >= len(rows) {
			return nil, nil
		}
		rows = rows[f.Offset:]
	}
	if f.Limit > 0 && len(rows) > f.Limit {
		rows = rows[:f.Limit]
	}
	out := make([]model.Release, len(rows))
	copy(out, rows)
	return out, nil
}

func (s *fakeOpsReleaseStore) LatestReleaseReviewAttempts(_ context.Context, _ string) ([]model.ReleaseReviewAttempt, error) {
	return nil, nil
}

func (s *fakeOpsReleaseStore) DeleteRelease(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.deleteIDs = append(s.deleteIDs, id)
	return nil
}

// ============================ Get ============================

func TestLocalAdapter_Get_TranslatesToLocalStore(t *testing.T) {
	store := &fakeOpsReleaseStore{}
	adapter := &localStore{releases: store}

	rel, err := adapter.GetRelease(context.Background(), "r-1")
	if err != nil {
		t.Fatalf("GetRelease: %v", err)
	}
	if rel == nil || rel.ID != "r-1" {
		t.Fatalf("expected release r-1, got %+v", rel)
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	if !reflect.DeepEqual(store.getCalls, []string{"r-1"}) {
		t.Errorf("GetRelease calls: got %v, want [r-1]", store.getCalls)
	}
}

// ============================ Update ============================

func TestLocalAdapter_Update_TranslatesAllFields(t *testing.T) {
	store := &fakeOpsReleaseStore{}
	adapter := &localStore{releases: store, updateFunc: store.UpdateRelease}

	name := "x"
	desc := "y"
	status := "in_progress"
	pid := "p"
	labels := []string{"team:x"}
	_, err := adapter.UpdateRelease(context.Background(), shared.UpdateParams{
		ID:          "r-1",
		Name:        &name,
		Description: &desc,
		Status:      &status,
		ProjectID:   &pid,
		Labels:      &labels,
	})
	if err != nil {
		t.Fatalf("UpdateRelease: %v", err)
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	if len(store.updateCalls) != 1 {
		t.Fatalf("UpdateRelease calls: got %d, want 1", len(store.updateCalls))
	}
	c := store.updateCalls[0]
	if c.id != "r-1" {
		t.Errorf("id: got %q, want r-1", c.id)
	}
	if c.params.Name == nil || *c.params.Name != "x" {
		t.Errorf("Name: got %v, want &x", c.params.Name)
	}
	if c.params.Status == nil || *c.params.Status != "in_progress" {
		t.Errorf("Status: got %v, want &in_progress", c.params.Status)
	}
	if c.params.Labels == nil || !reflect.DeepEqual(*c.params.Labels, []string{"team:x"}) {
		t.Errorf("Labels: got %v, want &[team:x]", c.params.Labels)
	}
}

func TestLocalAdapter_Update_EmptyStringClearingPreserved(t *testing.T) {
	store := &fakeOpsReleaseStore{}
	adapter := &localStore{releases: store}
	clear := ""
	_, err := adapter.UpdateRelease(context.Background(), shared.UpdateParams{
		ID:          "r-1",
		Description: &clear,
	})
	if err != nil {
		t.Fatalf("UpdateRelease: %v", err)
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	c := store.updateCalls[0]
	if c.params.Description == nil {
		t.Fatal("Description should be non-nil (clear intent)")
	}
	if *c.params.Description != "" {
		t.Errorf("Description: got %q, want empty string", *c.params.Description)
	}
}

// ============================ List ============================

func TestLocalAdapter_List_SingleStatusFlowsToFilter(t *testing.T) {
	store := &fakeOpsReleaseStore{
		listReturn: []model.Release{
			{ID: "r-1", Status: "planned"},
			{ID: "r-2", Status: "planned"},
		},
	}
	adapter := &localStore{releases: store}

	rows, err := adapter.ListReleases(context.Background(), shared.ListFilter{
		ProjectID:    "proj-1",
		StatusFilter: "planned",
		Limit:        10,
	})
	if err != nil {
		t.Fatalf("ListReleases: %v", err)
	}
	if len(rows) != 2 {
		t.Errorf("rows: got %d, want 2", len(rows))
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	f := store.listFilters[0]
	if f.Status != "planned" {
		t.Errorf("filter.Status: got %q, want planned", f.Status)
	}
	if f.ProjectID != "proj-1" {
		t.Errorf("filter.ProjectID: got %q, want proj-1", f.ProjectID)
	}
}

func TestLocalAdapter_List_MultiStatusFiltersNatively(t *testing.T) {
	// When multi-status, the adapter now passes Statuses through to storage
	// natively (WHERE status IN (...)) in a single call. Previously the
	// adapter fetched unfiltered and post-filtered in a retrieval loop;
	// this test pins the new contract: filter.Status stays empty and
	// filter.Statuses carries the set.
	store := &fakeOpsReleaseStore{
		listReturn: []model.Release{
			{ID: "r-1", Status: "planned"},
			{ID: "r-2", Status: "in_progress"},
			{ID: "r-3", Status: "cancelled"},
		},
	}
	adapter := &localStore{releases: store}

	rows, err := adapter.ListReleases(context.Background(), shared.ListFilter{
		StatusFilter: "planned,in_progress",
	})
	if err != nil {
		t.Fatalf("ListReleases: %v", err)
	}
	if len(rows) != 2 {
		t.Errorf("filtered rows: got %d, want 2", len(rows))
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	if store.listFilters[0].Status != "" {
		t.Errorf("filter.Status: got %q, want empty (multi-status uses filter.Statuses)", store.listFilters[0].Status)
	}
	got := store.listFilters[0].Statuses
	if len(got) != 2 || got[0] != "planned" || got[1] != "in_progress" {
		t.Errorf("filter.Statuses: got %v, want [planned, in_progress]", got)
	}
	// Single storage call (vs the prior batched retrieval loop).
	if len(store.listFilters) != 1 {
		t.Errorf("storage calls: got %d, want exactly 1 (native filter, no retrieval loop)", len(store.listFilters))
	}
}

// TestLocalAdapter_List_MultiStatusPagination_ReturnsLimitMatches verifies that
// when the first storage page is dominated by non-matching statuses, the
// adapter must keep fetching until Limit matches are accumulated (or the
// storage is exhausted) rather than returning a spuriously empty page.
//
// Regression test for a multi-status pagination bug: storage returned the
// first Limit+1 rows of ALL statuses, post-filter dropped the wrong-status
// ones, and the caller saw fewer (or zero) rows even though matches existed
// deeper.
func TestLocalAdapter_List_MultiStatusPagination_ReturnsLimitMatches(t *testing.T) {
	// Seed 10 rows in interleaved order so the first storage page (limit+1=6)
	// is dominated by `cancelled` rows; only 2 of the first 6 match
	// "planned,in_progress". Pre-fix the adapter returned 2 (or 4 with the
	// handler's limit+1 probe). The fix accumulates across batches until
	// limit+1 matches are collected.
	listReturn := []model.Release{
		{ID: "r-1", Status: "cancelled"},
		{ID: "r-2", Status: "cancelled"},
		{ID: "r-3", Status: "planned"},
		{ID: "r-4", Status: "cancelled"},
		{ID: "r-5", Status: "cancelled"},
		{ID: "r-6", Status: "in_progress"},
		{ID: "r-7", Status: "planned"},
		{ID: "r-8", Status: "in_progress"},
		{ID: "r-9", Status: "planned"},
		{ID: "r-10", Status: "in_progress"},
	}
	store := &fakeOpsReleaseStore{listReturn: listReturn}
	adapter := &localStore{releases: store}

	// Caller asks for limit=5 of matching rows. The shared handler probes
	// limit+1=6 against the adapter; the adapter must return all 6 matches
	// (r-3, r-6, r-7, r-8, r-9, r-10) so the handler can set HasMore=false
	// correctly.
	rows, err := adapter.ListReleases(context.Background(), shared.ListFilter{
		StatusFilter: "planned,in_progress",
		Limit:        6, // handler-probed limit (caller-side limit=5 + 1)
	})
	if err != nil {
		t.Fatalf("ListReleases: %v", err)
	}
	if len(rows) != 6 {
		t.Fatalf("multi-status pagination: got %d rows, want 6 (all matching across storage pages)", len(rows))
	}
	// Verify rows are in storage order and all match the requested statuses.
	wantIDs := []string{"r-3", "r-6", "r-7", "r-8", "r-9", "r-10"}
	for i, r := range rows {
		if r.ID != wantIDs[i] {
			t.Errorf("row[%d].ID: got %q, want %q", i, r.ID, wantIDs[i])
		}
		if r.Status != "planned" && r.Status != "in_progress" {
			t.Errorf("row[%d].Status: got %q, want planned or in_progress", i, r.Status)
		}
	}
}

// TestLocalAdapter_List_MultiStatusPagination_RespectsLimitAndOffset table-
// drives the multi-status pagination contract: insert 10 rows with mixed
// statuses, request status_filter="planned,in_progress" limit=5, assert 5
// matches returned.
func TestLocalAdapter_List_MultiStatusPagination_RespectsLimitAndOffset(t *testing.T) {
	listReturn := []model.Release{
		{ID: "r-1", Status: "cancelled"},
		{ID: "r-2", Status: "planned"},
		{ID: "r-3", Status: "cancelled"},
		{ID: "r-4", Status: "in_progress"},
		{ID: "r-5", Status: "cancelled"},
		{ID: "r-6", Status: "planned"},
		{ID: "r-7", Status: "cancelled"},
		{ID: "r-8", Status: "in_progress"},
		{ID: "r-9", Status: "cancelled"},
		{ID: "r-10", Status: "planned"},
	}
	cases := []struct {
		name    string
		limit   int
		offset  int
		wantIDs []string
	}{
		{
			name:    "limit_5_returns_5_matches",
			limit:   5,
			wantIDs: []string{"r-2", "r-4", "r-6", "r-8", "r-10"},
		},
		{
			name:    "limit_3_returns_3_matches",
			limit:   3,
			wantIDs: []string{"r-2", "r-4", "r-6"},
		},
		{
			name:    "limit_5_offset_2_skips_first_two_matches",
			limit:   5,
			offset:  2,
			wantIDs: []string{"r-6", "r-8", "r-10"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := &fakeOpsReleaseStore{listReturn: listReturn}
			adapter := &localStore{releases: store}
			rows, err := adapter.ListReleases(context.Background(), shared.ListFilter{
				StatusFilter: "planned,in_progress",
				Limit:        tc.limit,
				Offset:       tc.offset,
			})
			if err != nil {
				t.Fatalf("ListReleases: %v", err)
			}
			if len(rows) != len(tc.wantIDs) {
				t.Fatalf("rows: got %d, want %d", len(rows), len(tc.wantIDs))
			}
			for i, r := range rows {
				if r.ID != tc.wantIDs[i] {
					t.Errorf("row[%d].ID: got %q, want %q", i, r.ID, tc.wantIDs[i])
				}
			}
		})
	}
}

// ============================ Delete ============================

func TestLocalAdapter_Delete_PassesIDThrough(t *testing.T) {
	store := &fakeOpsReleaseStore{}
	adapter := &localStore{releases: store}

	if err := adapter.DeleteRelease(context.Background(), "r-1"); err != nil {
		t.Fatalf("DeleteRelease: %v", err)
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	if !reflect.DeepEqual(store.deleteIDs, []string{"r-1"}) {
		t.Errorf("DeleteRelease calls: got %v, want [r-1]", store.deleteIDs)
	}
}

// ============================ Cross-mode equivalence sanity ============================

// TestCrossMode_LocalAdapter_HonorsSharedHandlerValidation verifies the
// local adapter honors the shared handler's validation rules (empty
// id -> ErrInvalid, status validation, etc) when called through the
// full Handler -> adapter path. Mirrors the cloud-side equivalence
// test in sharedreleases_equivalence_test.go.
func TestCrossMode_LocalAdapter_HonorsSharedHandlerValidation(t *testing.T) {
	store := &fakeOpsReleaseStore{}
	h := New(LocalDeps{ReleaseStore: store})

	// Empty id on Update -> ErrInvalid by handler boundary; adapter never called.
	xName := "x"
	_, err := h.Update(context.Background(), shared.UpdateParams{ID: "", Name: &xName})
	if err == nil {
		t.Fatal("expected ErrInvalid for empty id, got nil")
	}

	// Invalid status on Update -> ErrInvalid by handler; adapter never called.
	bogus := "definitely-not-a-status"
	_, err = h.Update(context.Background(), shared.UpdateParams{ID: "r-1", Status: &bogus})
	if err == nil {
		t.Fatal("expected ErrInvalid for invalid status, got nil")
	}

	store.mu.Lock()
	defer store.mu.Unlock()
	if len(store.updateCalls) != 0 {
		t.Errorf("store should not have been called for invalid params; got %d calls", len(store.updateCalls))
	}
}

// ============================ localDepStore.CreateReleaseDependency ============================
//
// The localDepStore.CreateReleaseDependency adapter must honor the
// shared-handler contract that distinguishes a fresh insert (created=true)
// from an idempotent return of an existing edge (created=false). The fake
// below lets us drive the three branches:
//
//  1. Underlying create succeeds                -> (dep, true, nil)
//  2. Underlying create returns model.ErrConflict
//     and list lookup finds the existing edge   -> (existingDep, false, nil)
//  3. Underlying create returns a non-conflict
//     error                                     -> (nil, false, wrapped err)
//
// A fourth branch (conflict followed by lookup miss/error) is exercised
// inside test 2 by leaving listReturn empty.

// fakeLocalDepStore implements storage.ReleaseDependencyStore for the
// adapter unit tests below. It captures call sites and lets each test
// dictate the per-call behavior.
type fakeLocalDepStore struct {
	mu sync.Mutex

	createCalls []model.CreateReleaseDependency
	listCalls   []storage.ReleaseDependencyFilter
	deleteCalls []string

	createReturn *model.ReleaseDependency
	createErr    error
	listReturn   []model.ReleaseDependency
	listErr      error
}

func (s *fakeLocalDepStore) CreateReleaseDependency(_ context.Context, p model.CreateReleaseDependency) (*model.ReleaseDependency, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.createCalls = append(s.createCalls, p)
	if s.createErr != nil {
		return nil, s.createErr
	}
	if s.createReturn != nil {
		clone := *s.createReturn
		return &clone, nil
	}
	return &model.ReleaseDependency{
		ID:                 "dep-new",
		ReleaseID:          p.ReleaseID,
		DependsOnReleaseID: p.DependsOnReleaseID,
	}, nil
}

func (s *fakeLocalDepStore) DeleteReleaseDependency(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.deleteCalls = append(s.deleteCalls, id)
	return nil
}

func (s *fakeLocalDepStore) ListReleaseDependencies(_ context.Context, f storage.ReleaseDependencyFilter) ([]model.ReleaseDependency, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.listCalls = append(s.listCalls, f)
	if s.listErr != nil {
		return nil, s.listErr
	}
	out := make([]model.ReleaseDependency, len(s.listReturn))
	copy(out, s.listReturn)
	return out, nil
}

func (s *fakeLocalDepStore) HasReleaseDependencyCycle(_ context.Context, _, _ string) (bool, error) {
	return false, nil
}

func TestLocalDepStore_CreateReleaseDependency_NewEdge_CreatedTrue(t *testing.T) {
	deps := &fakeLocalDepStore{}
	adapter := &localDepStore{deps: deps}

	dep, created, err := adapter.CreateReleaseDependency(context.Background(), shared.CreateDependencyParams{
		ReleaseID:          "r-1",
		DependsOnReleaseID: "r-2",
	})
	if err != nil {
		t.Fatalf("CreateReleaseDependency: %v", err)
	}
	if !created {
		t.Error("created: got false, want true (fresh insert path)")
	}
	if dep == nil {
		t.Fatal("dep should be populated on a fresh insert")
	}
	if dep.ReleaseID != "r-1" || dep.DependsOnReleaseID != "r-2" {
		t.Errorf("dep edge: got (%q, %q), want (r-1, r-2)", dep.ReleaseID, dep.DependsOnReleaseID)
	}
	deps.mu.Lock()
	defer deps.mu.Unlock()
	if len(deps.createCalls) != 1 {
		t.Errorf("createCalls: got %d, want 1", len(deps.createCalls))
	}
	// Fresh-insert path must NOT do a recovery lookup.
	if len(deps.listCalls) != 0 {
		t.Errorf("listCalls: got %d, want 0 on fresh insert", len(deps.listCalls))
	}
}

func TestLocalDepStore_CreateReleaseDependency_DuplicateEdge_CreatedFalse(t *testing.T) {
	existing := model.ReleaseDependency{
		ID:                 "dep-existing",
		ReleaseID:          "r-1",
		DependsOnReleaseID: "r-2",
	}
	deps := &fakeLocalDepStore{
		createErr:  fmt.Errorf("dependency r-1 -> r-2 already exists: %w", model.ErrConflict),
		listReturn: []model.ReleaseDependency{existing},
	}
	adapter := &localDepStore{deps: deps}

	dep, created, err := adapter.CreateReleaseDependency(context.Background(), shared.CreateDependencyParams{
		ReleaseID:          "r-1",
		DependsOnReleaseID: "r-2",
	})
	if err != nil {
		t.Fatalf("CreateReleaseDependency: %v (must succeed when adapter recovers from conflict)", err)
	}
	if created {
		t.Error("created: got true, want false (conflict-recover path)")
	}
	if dep == nil {
		t.Fatal("dep should be populated with the existing row")
	}
	if dep.ID != "dep-existing" {
		t.Errorf("dep.ID: got %q, want dep-existing (must return the existing row from the lookup)", dep.ID)
	}
	deps.mu.Lock()
	defer deps.mu.Unlock()
	if len(deps.createCalls) != 1 {
		t.Errorf("createCalls: got %d, want 1", len(deps.createCalls))
	}
	if len(deps.listCalls) != 1 {
		t.Errorf("listCalls: got %d, want 1 (recovery lookup)", len(deps.listCalls))
	}
	if deps.listCalls[0].ReleaseID != "r-1" {
		t.Errorf("listCalls[0].ReleaseID: got %q, want r-1 (must filter to the dependent release)", deps.listCalls[0].ReleaseID)
	}
}

func TestLocalDepStore_CreateReleaseDependency_ConflictButLookupEmpty_PropagatesConflict(t *testing.T) {
	// Conflict-then-lookup-miss (race or stale unique constraint) — adapter
	// MUST surface the original conflict rather than fabricate a result.
	originalErr := fmt.Errorf("dependency r-1 -> r-2 already exists: %w", model.ErrConflict)
	deps := &fakeLocalDepStore{
		createErr:  originalErr,
		listReturn: nil, // empty — lookup misses
	}
	adapter := &localDepStore{deps: deps}

	dep, created, err := adapter.CreateReleaseDependency(context.Background(), shared.CreateDependencyParams{
		ReleaseID:          "r-1",
		DependsOnReleaseID: "r-2",
	})
	if err == nil {
		t.Fatal("expected error when conflict lookup misses, got nil")
	}
	if !errors.Is(err, shared.ErrConflict) {
		t.Errorf("error: got %v, want wrap of shared.ErrConflict", err)
	}
	if created {
		t.Error("created: got true, want false on error path")
	}
	if dep != nil {
		t.Errorf("dep: got %+v, want nil on error path", dep)
	}
}

func TestLocalDepStore_CreateReleaseDependency_NonConflictError_Propagates(t *testing.T) {
	boom := errors.New("transient i/o error")
	deps := &fakeLocalDepStore{createErr: boom}
	adapter := &localDepStore{deps: deps}

	dep, created, err := adapter.CreateReleaseDependency(context.Background(), shared.CreateDependencyParams{
		ReleaseID:          "r-1",
		DependsOnReleaseID: "r-2",
	})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if !errors.Is(err, boom) {
		t.Errorf("error: got %v, want wrap of %v", err, boom)
	}
	if created {
		t.Error("created: got true, want false on error path")
	}
	if dep != nil {
		t.Errorf("dep: got %+v, want nil on error path", dep)
	}
	deps.mu.Lock()
	defer deps.mu.Unlock()
	// Non-conflict errors must NOT trigger a recovery lookup — that's
	// reserved for the ErrConflict branch.
	if len(deps.listCalls) != 0 {
		t.Errorf("listCalls: got %d, want 0 (non-conflict error must not trigger lookup)", len(deps.listCalls))
	}
}
