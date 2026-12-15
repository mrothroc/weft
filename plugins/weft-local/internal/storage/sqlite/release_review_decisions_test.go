package sqlite

import (
	"context"
	"errors"
	"testing"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/releasecode"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// TestReleaseReviewAttemptsReadOnRootAndTxStore pins the required ReleaseStore
// read on both the root handle and an open transaction handle: both must return
// the highest-sequence attempt per slot, ordered by slot.
func TestReleaseReviewAttemptsReadOnRootAndTxStore(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	admitTestAttempt(t, store, "r1", "beta")
	admitTestAttempt(t, store, "r1", "alpha")

	assertSlots := func(t *testing.T, got []model.ReleaseReviewAttempt) {
		t.Helper()
		if len(got) != 2 {
			t.Fatalf("attempts = %d, want 2", len(got))
		}
		if got[0].Slot != "alpha" || got[1].Slot != "beta" {
			t.Fatalf("attempt slots = %q, %q; want alpha, beta", got[0].Slot, got[1].Slot)
		}
	}

	root, err := store.LatestReleaseReviewAttempts(ctx, "r1")
	if err != nil {
		t.Fatalf("root read: %v", err)
	}
	assertSlots(t, root)

	err = store.WithTx(ctx, func(tx storage.Store) error {
		inTx, err := tx.LatestReleaseReviewAttempts(ctx, "r1")
		if err != nil {
			return err
		}
		assertSlots(t, inTx)
		return nil
	})
	if err != nil {
		t.Fatalf("tx read: %v", err)
	}
}

// TestReleaseReviewDecisionWriteIsTransactionBound pins the transaction-only
// writer: a rolled-back transaction leaves no row, and a committed one leaves
// exactly one row with a store-assigned sequence.
func TestReleaseReviewDecisionWriteIsTransactionBound(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	decision := releasecode.ReleaseReviewDecision{
		ReleaseID:         "r1",
		Target:            "/repo",
		HeadCommit:        "abc",
		PolicySHA256:      "policy",
		SelectedResultIDs: []string{"res-1"},
		Outcome:           releasecode.ReleaseReviewDecisionApproved,
	}

	rollback := errors.New("rollback the deploy")
	err := store.WithTx(ctx, func(tx storage.Store) error {
		writer, ok := tx.(storage.ReleaseReviewDecisionWriter)
		if !ok {
			t.Fatalf("transaction store does not implement ReleaseReviewDecisionWriter")
		}
		if err := writer.AppendReleaseReviewDecision(ctx, decision, time.Now()); err != nil {
			return err
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatalf("aborted transaction err = %v, want rollback", err)
	}
	if n := countReleaseReviewDecisions(t, store, "r1"); n != 0 {
		t.Fatalf("decisions after rollback = %d, want 0", n)
	}

	err = store.WithTx(ctx, func(tx storage.Store) error {
		writer, ok := tx.(storage.ReleaseReviewDecisionWriter)
		if !ok {
			t.Fatalf("transaction store does not implement ReleaseReviewDecisionWriter")
		}
		return writer.AppendReleaseReviewDecision(ctx, decision, time.Now())
	})
	if err != nil {
		t.Fatalf("committed write: %v", err)
	}
	if n := countReleaseReviewDecisions(t, store, "r1"); n != 1 {
		t.Fatalf("decisions after commit = %d, want 1", n)
	}
	var sequence int64
	if err := store.DB().QueryRowContext(ctx,
		`SELECT sequence FROM release_review_decisions WHERE release_id = 'r1'`).Scan(&sequence); err != nil {
		t.Fatalf("read assigned sequence: %v", err)
	}
	if sequence <= 0 {
		t.Fatalf("assigned sequence = %d, want > 0", sequence)
	}
}

func countReleaseReviewDecisions(t *testing.T, store *SQLiteStore, releaseID string) int {
	t.Helper()
	var n int
	if err := store.DB().QueryRowContext(context.Background(),
		`SELECT COUNT(*) FROM release_review_decisions WHERE release_id = ?`, releaseID).Scan(&n); err != nil {
		t.Fatalf("count decisions: %v", err)
	}
	return n
}
