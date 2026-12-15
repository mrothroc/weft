package weftlocal

import (
	"context"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/storeinit"
)

// TestLazyStore_LatestReleaseReviewAttemptsForwards pins the required
// ReleaseStore read through the lazy handle: it resolves the opened store and
// returns that store's rows without a type assertion or an unavailable branch.
func TestLazyStore_LatestReleaseReviewAttemptsForwards(t *testing.T) {
	root, path := initializedLazyStoreProject(t)
	store, err := sqlite.New(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	ctx := context.Background()
	if _, err := store.AdmitReleaseReviewAttempt(ctx, model.AdmitReleaseReviewAttempt{
		ProjectID: "p", ReleaseID: "r1", Slot: "static",
		OwnerPluginID: "weft-local", OwnerSource: "bundled", OwnerComponent: "gates",
		AdapterVersion: "1", ConfigSHA256: "c", PolicySHA256: "p",
	}); err != nil {
		t.Fatal(err)
	}
	l := &lazyStore{dbPath: path, projectRoot: root, handle: storeinit.NewLazyHandle(func() (storage.Store, error) { return store, nil }, nil)}
	got, err := l.LatestReleaseReviewAttempts(ctx, "r1")
	if err != nil {
		t.Fatalf("LatestReleaseReviewAttempts: %v", err)
	}
	if len(got) != 1 || got[0].Slot != "static" {
		t.Fatalf("attempts = %+v, want one static row", got)
	}
}
