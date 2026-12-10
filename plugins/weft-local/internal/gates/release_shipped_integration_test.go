package gates

// release_shipped_integration_test.go is the headline witness
// test: drives a release-scoped code review through the plugin-internal
// sqlite store, reads back via the release_id-filtered list, then runs
// the release_shipped gate's Q4 stale-snapshot subcheck end-to-end.
//
// Previously the plugin-internal sqlite store silently dropped
// release_id + source_sha on insert (the legacy 7-column INSERT/SELECT
// pretended those columns didn't exist even though the v28->v29
// migration had added them). The gate's Q4 check requires both sides
// of a SHA pair to flag staleness — when the latest review's source_sha
// reads back as "" the check short-circuits to "no comparison possible"
// and silently passes. This test would have failed pre-fix because
// got.SourceSHA would have been "" rather than the seeded fingerprint.

import (
	"context"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

// TestReleaseShippedGate_Q4Staleness_AgainstPluginInternalStore proves
// the full Q4 staleness path against the plugin-internal sqlite store:
//
//  1. Open the plugin-internal sqlite store.
//  2. Seed a release-scoped code review with source_sha="sha-OLD".
//  3. Read it back via the release_id-filtered list — confirms persist
//     + read round-trip works (this is the layer an earlier fix targets).
//  4. Construct CodeReviewEvidence with mismatched SHAs (release current
//     SHA is "sha-NEW", latest review SHA is the seeded "sha-OLD").
//  5. Run ReleaseShippedGate.Check.
//  6. Assert: gate passes (Q4 WARNING is non-blocking) AND violations
//     include code_review_stale with severity WARNING.
//
// This is the integration witness that the plugin-internal store path
// can now feed the gate's Q4 subcheck. Before the fix, step 3 would
// return SourceSHA="" so step 4's evidence would have an empty
// LatestSourceSHA and the Q4 subcheck would silently skip (the "no
// comparison possible" short-circuit).
func TestReleaseShippedGate_Q4Staleness_AgainstPluginInternalStore(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")

	s, err := sqlite.New(dbPath, tmpDir, false)
	if err != nil {
		t.Fatalf("sqlite.New: %v", err)
	}
	defer func() { _ = s.Close() }()

	ctx := context.Background()

	// Seed project + release + task so the review_result FK to tasks
	// resolves. The release we'll later evidence-check carries the
	// "current" source_sha; the cached review carries the "older" SHA
	// so the Q4 subcheck flags staleness.
	proj, err := s.CreateProject(ctx, model.CreateProject{Name: "test-project"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	rel, err := s.CreateRelease(ctx, model.CreateRelease{ProjectID: proj.ID, Name: "r1"})
	if err != nil {
		t.Fatalf("CreateRelease: %v", err)
	}
	task, err := s.CreateTask(ctx, model.CreateTask{
		ProjectID: proj.ID,
		Title:     "seed",
		Priority:  "medium",
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	// Seed a release-scoped APPROVED code review with the older
	// source_sha. The Q4 subcheck only fires when verdict=='approved'
	// (otherwise the verdict-level finding dominates per
	// release_shipped.go.runCodeReviewEvidenceCheck).
	seeded, err := s.CreateReviewResult(ctx, model.CreateReviewResult{
		TaskID:       task.ID,
		ReleaseID:    rel.ID,
		ReviewType:   model.ReviewTypeCode,
		Verdict:      model.ReviewVerdictApproved,
		FindingsJSON: `[]`,
		SourceSHA:    "sha-OLD",
	})
	if err != nil {
		t.Fatalf("CreateReviewResult: %v", err)
	}

	// Layer-1 witness: read back via release_id filter must surface
	// the seeded SourceSHA. Previously this was "" (silent data loss).
	listed, err := s.ListReviewResults(ctx, storage.ReviewResultFilter{
		ReleaseID:  rel.ID,
		ReviewType: model.ReviewTypeCode,
		Limit:      1,
	})
	if err != nil {
		t.Fatalf("ListReviewResults: %v", err)
	}
	if len(listed) != 1 {
		t.Fatalf("ListReviewResults len = %d, want 1", len(listed))
	}
	if listed[0].SourceSHA != "sha-OLD" {
		t.Fatalf("listed[0].SourceSHA = %q, want %q (the fix that this test exists to witness)", listed[0].SourceSHA, "sha-OLD")
	}
	if listed[0].ReleaseID != rel.ID {
		t.Errorf("listed[0].ReleaseID = %q, want %q", listed[0].ReleaseID, rel.ID)
	}
	if listed[0].ID != seeded.ID {
		t.Errorf("listed[0].ID = %q, want %q", listed[0].ID, seeded.ID)
	}

	// Layer-2 witness: feed the gate with mismatched SHAs and confirm
	// the Q4 WARNING fires. The handler-shaped evidence wires the
	// release's current SHA into ReleaseSourceSHA and the latest
	// review's SHA into LatestSourceSHA; staleness fires when they
	// differ and the verdict is approved.
	codeReview := CodeReviewEvidence{
		Required:         true,
		LatestVerdict:    listed[0].Verdict,
		LatestSourceSHA:  listed[0].SourceSHA,
		ReleaseSourceSHA: "sha-NEW",
	}
	res, err := NewReleaseShippedGate().Check(ctx, withCompleteReviewContract(gate.StageOutput{
		Data: ReleaseDeployInput{
			ReleaseID:          rel.ID,
			TaskCount:          1,
			CompletedTaskCount: 1,
			Resolution:         cleanPushedResolution(t),
			CodeReview:         codeReview,
		},
	}))
	if err != nil {
		t.Fatalf("ReleaseShippedGate.Check: %v", err)
	}
	if !res.Passed {
		t.Errorf("gate must pass (WARNING is non-blocking); got violations: %+v", res.Violations)
	}
	var foundStale bool
	for _, v := range res.Violations {
		if v.Type == "code_review_stale" {
			foundStale = true
			if v.Severity != "WARNING" {
				t.Errorf("code_review_stale severity = %q, want WARNING", v.Severity)
			}
		}
	}
	if !foundStale {
		t.Errorf("expected code_review_stale violation in result; got %+v", res.Violations)
	}
}

// TestReleaseShippedGate_Q4Staleness_NoWarningOnSHAMatch is the
// counter-test: when ReleaseSourceSHA == LatestSourceSHA the Q4
// subcheck must NOT emit a code_review_stale violation. Proves the
// staleness fire is gated on a real mismatch and not a flake.
func TestReleaseShippedGate_Q4Staleness_NoWarningOnSHAMatch(t *testing.T) {
	codeReview := CodeReviewEvidence{
		Required:         true,
		LatestVerdict:    model.ReviewVerdictApproved,
		LatestSourceSHA:  "sha-SAME",
		ReleaseSourceSHA: "sha-SAME",
	}
	res, err := NewReleaseShippedGate().Check(context.Background(), withCompleteReviewContract(gate.StageOutput{
		Data: ReleaseDeployInput{
			ReleaseID:          "r1",
			TaskCount:          0,
			CompletedTaskCount: 0,
			Resolution:         cleanPushedResolution(t),
			CodeReview:         codeReview,
		},
	}))
	if err != nil {
		t.Fatalf("ReleaseShippedGate.Check: %v", err)
	}
	if !res.Passed {
		t.Errorf("gate must pass when SHAs match; got violations: %+v", res.Violations)
	}
	for _, v := range res.Violations {
		if v.Type == "code_review_stale" {
			t.Errorf("unexpected code_review_stale violation when SHAs match: %+v", v)
		}
	}
}
