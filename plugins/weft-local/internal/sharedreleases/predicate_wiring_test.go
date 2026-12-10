package sharedreleases

import (
	"context"
	"errors"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	shared "wefthq.dev/weft/plugins/weft-local/sharedhandlers/releases"
)

func TestNew_WiresExactMatchReleaseStatusPredicate(t *testing.T) {
	store := &fakeOpsReleaseStore{}
	h := New(LocalDeps{
		ReleaseStore: store,
		UpdateFunc: func(ctx context.Context, id string, p model.UpdateRelease) (*model.Release, error) {
			return store.UpdateRelease(ctx, id, p)
		},
	})

	capitalized := "Planned"
	_, err := h.Update(context.Background(), shared.UpdateParams{ID: "r-1", Status: &capitalized})
	if err == nil || !errors.Is(err, shared.ErrInvalid) {
		t.Fatalf("expected shared.ErrInvalid for capitalized status, got %v", err)
	}

	planned := "planned"
	res, err := h.Update(context.Background(), shared.UpdateParams{ID: "r-1", Status: &planned})
	if err != nil {
		t.Fatalf("Update planned: %v", err)
	}
	if res == nil || res.Release == nil {
		t.Fatal("result.Release should be populated")
	}
	if res.Release.Status != "planned" {
		t.Fatalf("status: got %q, want planned", res.Release.Status)
	}
}
