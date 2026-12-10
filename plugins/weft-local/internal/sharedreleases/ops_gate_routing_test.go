package sharedreleases

import (
	"context"
	"errors"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	shared "wefthq.dev/weft/plugins/weft-local/sharedhandlers/releases"
)

type updateFuncRecorder struct {
	called bool
	id     string
	params model.UpdateRelease
}

func TestLocalAdapter_Update_GateRouting(t *testing.T) {
	ptr := func(s string) *string { return &s }

	cases := []struct {
		name         string
		params       shared.UpdateParams
		setup        func(*fakeOpsReleaseStore, *updateFuncRecorder) *shared.Handler
		wantErrIs    error
		wantRawCalls int
		verify       func(*testing.T, *shared.UpdateResult, *updateFuncRecorder, *fakeOpsReleaseStore)
	}{
		{
			name: "bypass-blocked",
			params: shared.UpdateParams{
				ID:     "r1",
				Status: ptr("deployed"),
			},
			setup: func(spy *fakeOpsReleaseStore, _ *updateFuncRecorder) *shared.Handler {
				return New(LocalDeps{ReleaseStore: spy})
			},
			wantErrIs:    shared.ErrForbidden,
			wantRawCalls: 0,
		},
		{
			name: "gated-route",
			params: shared.UpdateParams{
				ID:     "r1",
				Status: ptr("deployed"),
			},
			setup: func(spy *fakeOpsReleaseStore, rec *updateFuncRecorder) *shared.Handler {
				return New(LocalDeps{
					ReleaseStore: spy,
					UpdateFunc: func(_ context.Context, id string, p model.UpdateRelease) (*model.Release, error) {
						rec.called = true
						rec.id = id
						rec.params = p
						return &model.Release{ID: id, Name: "via-gate", Status: *p.Status}, nil
					},
				})
			},
			wantRawCalls: 0,
			verify: func(t *testing.T, res *shared.UpdateResult, rec *updateFuncRecorder, _ *fakeOpsReleaseStore) {
				t.Helper()
				if !rec.called {
					t.Fatal("UpdateFunc should be called for status updates")
				}
				if rec.id != "r1" {
					t.Fatalf("UpdateFunc id: got %q, want r1", rec.id)
				}
				if rec.params.Status == nil || *rec.params.Status != "deployed" {
					t.Fatalf("UpdateFunc status: got %v, want &deployed", rec.params.Status)
				}
				if res == nil || res.Release == nil {
					t.Fatal("result.Release should be populated")
				}
				if res.Release.ID != "r1" || res.Release.Status != "deployed" || res.Release.Name != "via-gate" {
					t.Fatalf("Release: got %+v, want id r1, status deployed, name via-gate", res.Release)
				}
			},
		},
		{
			name: "metadata-fallback",
			params: shared.UpdateParams{
				ID:   "r1",
				Name: ptr("x"),
			},
			setup: func(spy *fakeOpsReleaseStore, _ *updateFuncRecorder) *shared.Handler {
				spy.updateReturn = &model.Release{ID: "r1", Name: "x", Status: "planned"}
				return New(LocalDeps{ReleaseStore: spy})
			},
			wantRawCalls: 1,
			verify: func(t *testing.T, res *shared.UpdateResult, _ *updateFuncRecorder, spy *fakeOpsReleaseStore) {
				t.Helper()
				if res == nil || res.Release == nil {
					t.Fatal("result.Release should be populated")
				}
				if res.Release.Name != "x" {
					t.Fatalf("Release.Name: got %q, want x", res.Release.Name)
				}
				spy.mu.Lock()
				defer spy.mu.Unlock()
				if spy.updateCalls[0].params.Name == nil || *spy.updateCalls[0].params.Name != "x" {
					t.Fatalf("raw UpdateRelease Name: got %v, want &x", spy.updateCalls[0].params.Name)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			spy := &fakeOpsReleaseStore{}
			rec := &updateFuncRecorder{}
			h := tc.setup(spy, rec)

			res, err := h.Update(context.Background(), tc.params)
			if tc.wantErrIs != nil {
				if err == nil {
					t.Fatal("expected error, got nil")
				}
				if !errors.Is(err, tc.wantErrIs) {
					t.Fatalf("error: got %v, want errors.Is(..., %v)", err, tc.wantErrIs)
				}
			} else if err != nil {
				t.Fatalf("Update: %v", err)
			}

			spy.mu.Lock()
			rawCalls := len(spy.updateCalls)
			spy.mu.Unlock()
			if rawCalls != tc.wantRawCalls {
				t.Fatalf("raw UpdateRelease calls: got %d, want %d", rawCalls, tc.wantRawCalls)
			}
			if tc.verify != nil {
				tc.verify(t, res, rec, spy)
			}
		})
	}
}
