package sqlite

import (
	"context"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

func admitTestAttempt(t *testing.T, store *SQLiteStore, releaseID, slot string) *model.ReleaseReviewAttempt {
	t.Helper()
	a, err := store.AdmitReleaseReviewAttempt(context.Background(), model.AdmitReleaseReviewAttempt{
		ProjectID: "p", ReleaseID: releaseID, Slot: slot,
		OwnerPluginID: "weft-local", OwnerSource: "bundled", OwnerComponent: "gates",
		AdapterVersion: "1", ConfigSHA256: "config", PolicySHA256: "policy",
	})
	if err != nil {
		t.Fatalf("admit: %v", err)
	}
	return a
}

func TestReleaseReviewAttemptAdmitBindFinalize(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()

	admitted := admitTestAttempt(t, store, "r1", "static")
	if admitted.State != model.ReleaseReviewAttemptAdmitted || admitted.InputDigest != "" || admitted.ResultID != "" {
		t.Fatalf("admitted attempt = %+v", admitted)
	}

	bound, err := store.BindReleaseReviewAttemptScope(ctx, admitted.AttemptID, "digest-a")
	if err != nil {
		t.Fatalf("bind: %v", err)
	}
	if bound.State != model.ReleaseReviewAttemptBound || bound.InputDigest != "digest-a" {
		t.Fatalf("bound attempt = %+v", bound)
	}
	if _, err := store.BindReleaseReviewAttemptScope(ctx, admitted.AttemptID, "digest-b"); err == nil {
		t.Fatal("second bind was accepted")
	}

	result, err := store.FinalizeReleaseReviewAttempt(ctx, model.FinalizeReleaseReviewAttempt{
		AttemptID: admitted.AttemptID, Verdict: model.ReviewVerdictApproved,
		FindingsJSON: "[]", EvidenceJSON: `{"evidence_version":2}`,
	})
	if err != nil {
		t.Fatalf("finalize: %v", err)
	}
	if result.Verdict != model.ReviewVerdictApproved || result.ReleaseID != "r1" || result.TaskID != "" {
		t.Fatalf("finalized result = %+v", result)
	}
	if _, err := store.FinalizeReleaseReviewAttempt(ctx, model.FinalizeReleaseReviewAttempt{
		AttemptID: admitted.AttemptID, Verdict: model.ReviewVerdictRejected, FindingsJSON: "[]", EvidenceJSON: "{}",
	}); err == nil {
		t.Fatal("second finalize was accepted")
	}

	final, err := store.LatestReleaseReviewAttempt(ctx, "r1", "static")
	if err != nil {
		t.Fatal(err)
	}
	if final.State != model.ReleaseReviewAttemptFinalized || final.ResultID != result.ID {
		t.Fatalf("final attempt = %+v", final)
	}
}

func TestReleaseReviewLatestWinsAndAdmissionBlocksOlderRows(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()

	first := admitTestAttempt(t, store, "r1", "codex")
	if _, err := store.BindReleaseReviewAttemptScope(ctx, first.AttemptID, "digest-1"); err != nil {
		t.Fatal(err)
	}
	firstResult, err := store.FinalizeReleaseReviewAttempt(ctx, model.FinalizeReleaseReviewAttempt{
		AttemptID: first.AttemptID, Verdict: model.ReviewVerdictNeedsRevision, FindingsJSON: "[]", EvidenceJSON: "{}",
	})
	if err != nil {
		t.Fatal(err)
	}

	// The same digest replays the stored refusal.
	found, err := store.FindCompletedReleaseReviewResult(ctx, "r1", "codex", "digest-1")
	if err != nil {
		t.Fatal(err)
	}
	if found == nil || found.ID != firstResult.ID {
		t.Fatalf("replay lookup = %+v, want result %s", found, firstResult.ID)
	}

	// A newer admitted attempt with no result blocks the older row.
	second := admitTestAttempt(t, store, "r1", "codex")
	latest, err := store.LatestReleaseReviewAttempt(ctx, "r1", "codex")
	if err != nil {
		t.Fatal(err)
	}
	if latest.AttemptID != second.AttemptID {
		t.Fatalf("latest attempt = %s, want %s", latest.AttemptID, second.AttemptID)
	}
	if blocked, err := store.FindCompletedReleaseReviewResult(ctx, "r1", "codex", "digest-1"); err != nil || blocked != nil {
		t.Fatalf("older row was not blocked by newer admission: %+v err=%v", blocked, err)
	}

	// Finalizing the newer attempt with a different digest keeps the old digest
	// unresolved; the newer digest resolves.
	if _, err := store.BindReleaseReviewAttemptScope(ctx, second.AttemptID, "digest-2"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.FinalizeReleaseReviewAttempt(ctx, model.FinalizeReleaseReviewAttempt{
		AttemptID: second.AttemptID, Verdict: model.ReviewVerdictApproved, FindingsJSON: "[]", EvidenceJSON: "{}",
	}); err != nil {
		t.Fatal(err)
	}
	if stale, err := store.FindCompletedReleaseReviewResult(ctx, "r1", "codex", "digest-1"); err != nil || stale != nil {
		t.Fatalf("superseded digest resolved: %+v err=%v", stale, err)
	}
	if fresh, err := store.FindCompletedReleaseReviewResult(ctx, "r1", "codex", "digest-2"); err != nil || fresh == nil {
		t.Fatalf("current digest did not resolve: %+v err=%v", fresh, err)
	}
}

func TestReleaseReviewProducerLockRefusesSecondHolder(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()

	release, err := store.AcquireReleaseProducerLock(ctx, "r1")
	if err != nil {
		t.Fatalf("first lock: %v", err)
	}
	if _, err := store.AcquireReleaseProducerLock(ctx, "r1"); err == nil {
		t.Fatal("second lock holder was accepted")
	}
	// A different release is independent.
	otherRelease, err := store.AcquireReleaseProducerLock(ctx, "r2")
	if err != nil {
		t.Fatalf("independent release lock: %v", err)
	}
	otherRelease()
	release()

	again, err := store.AcquireReleaseProducerLock(ctx, "r1")
	if err != nil {
		t.Fatalf("relock after release: %v", err)
	}
	again()
}
