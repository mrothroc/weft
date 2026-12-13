package reviewchain

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/releasecode"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/reviewer"
)

type fakeReleaseReviewStore struct {
	storage.ReleaseReviewStore
	result *model.ReviewResult
}

func (f fakeReleaseReviewStore) FindCompletedReleaseReviewResult(context.Context, string, string, string) (*model.ReviewResult, error) {
	return f.result, nil
}

func storedEvidence(t *testing.T, disposition string) string {
	t.Helper()
	e := releasecode.EvidenceV2{
		Version:       releasecode.Version2,
		AttemptID:     "attempt-1",
		Slot:          "codex",
		ProjectID:     "p",
		ReleaseID:     "r",
		RequestSHA256: strings.Repeat("a", 64),
		PolicySHA256:  strings.Repeat("b", 64),
		Owner:         releasecode.Tuple{PluginID: "weft-local", DiscoverySource: "bundled", Component: "gates"},
		Provider:      releasecode.Tuple{PluginID: "command-reviewer", DiscoverySource: "user", Component: "command_review"},
		Adapter:       releasecode.Adapter{Version: "1", ConfigSHA256: strings.Repeat("c", 64)},
		ReviewerID:    "codex-reviewer",
		TrustKind:     "external",
		Model:         "review-model",
		Summary:       "judged",
		Disposition:   disposition,
		Complete:      true,
		Findings:      []releasecode.EvidenceFinding{},
	}
	if disposition == releasecode.DispositionUnable {
		e.Complete = false
		e.ReviewerID = ""
		e.TrustKind = ""
		e.Model = ""
		e.Summary = ""
		e.Reason = "reviewer timed out"
	} else {
		e.Findings = []releasecode.EvidenceFinding{{Severity: "HIGH", File: "a.go", Message: "m"}}
	}
	raw, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func replayRequest() reviewer.Request {
	return reviewer.Request{
		Version:   1,
		InputID:   strings.Repeat("a", 64),
		ProjectID: "p",
		ReleaseID: "r",
		Reviewer:  reviewer.Reviewer{ID: "codex"},
	}
}

func TestStorageReplayReturnsStoredVerdict(t *testing.T) {
	store := fakeReleaseReviewStore{result: &model.ReviewResult{
		ID:           "result-1",
		ReleaseID:    "r",
		ReviewType:   model.ReviewTypeCode,
		Verdict:      model.ReviewVerdictApproved,
		FindingsJSON: `[{"severity":"HIGH","file":"a.go","message":"m","category":"uncategorized"}]`,
		EvidenceJSON: storedEvidence(t, releasecode.DispositionApproved),
	}}
	outcome, ok, err := StorageReplay{Store: store}.Lookup(replayRequest())
	if err != nil {
		t.Fatalf("lookup: %v", err)
	}
	if !ok || outcome.Verdict == nil {
		t.Fatalf("stored verdict was not replayed: ok=%t outcome=%+v", ok, outcome)
	}
	if outcome.Verdict.Disposition != reviewer.Approved || outcome.Verdict.ReviewerID != "codex-reviewer" || outcome.Verdict.Model != "review-model" {
		t.Fatalf("replayed verdict = %+v", outcome.Verdict)
	}
	if len(outcome.Verdict.Findings) != 1 || outcome.Verdict.Findings[0].Severity != "HIGH" {
		t.Fatalf("replayed findings = %+v", outcome.Verdict.Findings)
	}
}

func TestStorageReplayDoesNotReplayNoVerdict(t *testing.T) {
	store := fakeReleaseReviewStore{result: &model.ReviewResult{
		ID:           "result-2",
		ReleaseID:    "r",
		ReviewType:   model.ReviewTypeCode,
		Verdict:      model.ReviewVerdictUnableToEvaluate,
		FindingsJSON: "[]",
		EvidenceJSON: storedEvidence(t, releasecode.DispositionUnable),
	}}
	outcome, ok, err := StorageReplay{Store: store}.Lookup(replayRequest())
	if err != nil {
		t.Fatalf("lookup: %v", err)
	}
	if ok || outcome.Verdict != nil {
		t.Fatalf("no-verdict row was replayed: ok=%t outcome=%+v", ok, outcome)
	}
}

func TestStorageReplayRejectsDigestMismatch(t *testing.T) {
	req := replayRequest()
	req.InputID = strings.Repeat("d", 64)
	store := fakeReleaseReviewStore{result: &model.ReviewResult{
		ID:           "result-3",
		ReleaseID:    "r",
		ReviewType:   model.ReviewTypeCode,
		Verdict:      model.ReviewVerdictApproved,
		FindingsJSON: "[]",
		EvidenceJSON: storedEvidence(t, releasecode.DispositionApproved),
	}}
	if _, ok, err := (StorageReplay{Store: store}).Lookup(req); err != nil || ok {
		t.Fatalf("digest mismatch replay: ok=%t err=%v", ok, err)
	}
	if _, _, err := (StorageReplay{}).Lookup(req); err == nil {
		t.Fatal("nil replay store did not refuse")
	}
}
