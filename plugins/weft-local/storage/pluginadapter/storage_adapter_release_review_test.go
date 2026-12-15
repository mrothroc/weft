package pluginadapter

import (
	"context"
	"testing"
)

// TestStorageAdapterLatestReleaseReviewAttemptsReportsNoRows pins the required
// ReleaseStore read on the cross-process route: the wire protocol carries no
// weft-local attempt entity, so it truthfully reports no rows and the deploy
// path takes the unchanged version 1 path.
func TestStorageAdapterLatestReleaseReviewAttemptsReportsNoRows(t *testing.T) {
	got, err := (&StorageAdapter{}).LatestReleaseReviewAttempts(context.Background(), "r1")
	if err != nil {
		t.Fatalf("LatestReleaseReviewAttempts: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("attempts = %d, want 0", len(got))
	}
}
