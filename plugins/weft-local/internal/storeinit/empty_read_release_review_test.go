package storeinit

import (
	"context"
	"testing"
)

// TestEmptyReadStore_LatestReleaseReviewAttemptsReportsNoRows pins the required
// ReleaseStore read: the empty read view cannot hold attempt rows, so it
// truthfully reports no rows rather than an unavailable read.
func TestEmptyReadStore_LatestReleaseReviewAttemptsReportsNoRows(t *testing.T) {
	got, err := (&emptyReadStore{}).LatestReleaseReviewAttempts(context.Background(), "r1")
	if err != nil {
		t.Fatalf("LatestReleaseReviewAttempts: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("attempts = %d, want 0", len(got))
	}
}
